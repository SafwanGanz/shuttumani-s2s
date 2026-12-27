package pipeline

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shuttumani/shuttumani-s2s/internal/audio"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/llm"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
	"github.com/shuttumani/shuttumani-s2s/internal/opus"
	"github.com/shuttumani/shuttumani-s2s/internal/session"
	"github.com/shuttumani/shuttumani-s2s/internal/stt"
	"github.com/shuttumani/shuttumani-s2s/internal/tts"
)

type Callbacks struct {
	OnTranscript func(text string)
	OnTextDelta  func(delta string)
	OnTextDone   func(fullText string)
	OnAudioChunk func(chunk []byte) error
	OnAudioDone  func()
}

// Engine coordinates the full real-time S2S pipeline:
// STT -> Conversation Manager -> Qwen3 LLM -> Sentence Segmenter
//     -> Concurrent Edge TTS Prefetch -> Streaming MP3->PCM -> Opus -> Client
type Engine struct {
	cfg     *config.Config
	stt     *stt.Client
	llm     *llm.Client
	tts     *tts.Client
	metrics *monitoring.Metrics
	logger  *slog.Logger
}

func NewEngine(
	cfg *config.Config,
	sttClient *stt.Client,
	llmClient *llm.Client,
	ttsClient *tts.Client,
	metrics *monitoring.Metrics,
	logger *slog.Logger,
) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		cfg:     cfg,
		stt:     sttClient,
		llm:     llmClient,
		tts:     ttsClient,
		metrics: metrics,
		logger:  logger,
	}
}

// TranscribeAndRespond runs STT on a complete 16 kHz mono utterance and then
// streams the LLM + TTS response back via callbacks.
func (e *Engine) TranscribeAndRespond(ctx context.Context, sess *session.Session, samples16k []float32, cb Callbacks) error {
	turnStart := time.Now()
	res, err := e.stt.Transcribe(ctx, samples16k)
	if err != nil {
		return fmt.Errorf("stt transcribe: %w", err)
	}
	text := res.Text
	if text == "" {
		return nil
	}
	if cb.OnTranscript != nil {
		cb.OnTranscript(text)
	}
	return e.RespondToText(ctx, sess, text, turnStart, cb)
}

type synthJob struct {
	text    string
	audioCh chan []byte
	doneCh  chan error
}

// RespondToText feeds user text into the session conversation manager, streams
// Qwen3 tokens, segments sentences, and synthesizes sentences concurrently while
// delivering audio strictly in order.
func (e *Engine) RespondToText(ctx context.Context, sess *session.Session, userText string, turnStart time.Time, cb Callbacks) error {
	sess.Conv.AddUserMessage(userText)
	settings := sess.Settings()

	prefetch := e.cfg.Session.PrefetchSentences
	if prefetch < 1 {
		prefetch = 2
	}
	jobs := make(chan *synthJob, prefetch)
	firstAudioRecorded := false
	var firstAudioMu sync.Mutex

	recordFirstAudio := func() {
		firstAudioMu.Lock()
		defer firstAudioMu.Unlock()
		if !firstAudioRecorded {
			firstAudioRecorded = true
			if e.metrics != nil {
				e.metrics.TotalFirstAudioLatency.Observe(time.Since(turnStart))
			}
		}
	}

	// Audio consumer goroutine: strictly ordered delivery of each sentence's audio.
	audioErrCh := make(chan error, 1)
	go func() {
		defer func() {
			if cb.OnAudioDone != nil && ctx.Err() == nil {
				cb.OnAudioDone()
			}
		}()
		var err error
		for job := range jobs {
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			for chunk := range job.audioCh {
				if ctx.Err() != nil {
					err = ctx.Err()
					break
				}
				recordFirstAudio()
				if cb.OnAudioChunk != nil {
					if cerr := cb.OnAudioChunk(chunk); cerr != nil {
						err = cerr
						break
					}
				}
			}
			jerr := <-job.doneCh
			if err == nil && jerr != nil {
				err = jerr
			}
			if err != nil {
				break
			}
		}
		audioErrCh <- err
	}()

	enqueueSentence := func(sentence string) {
		if sentence == "" || ctx.Err() != nil {
			return
		}
		job := &synthJob{
			text:    sentence,
			audioCh: make(chan []byte, 32),
			doneCh:  make(chan error, 1),
		}
		// Start concurrent synthesis immediately; audio delivery stays ordered via `jobs`.
		go func() {
			defer close(job.audioCh)
			err := e.synthesizeSentenceFormatted(ctx, sentence, settings, func(b []byte) error {
				select {
				case job.audioCh <- b:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			job.doneCh <- err
			close(job.doneCh)
		}()
		select {
		case jobs <- job:
		case <-ctx.Done():
		}
	}

	seg := NewSentenceSegmenter()
	var fullText string
	maxChars := sess.Conv.MaxResponseChars()

	llmErr := e.llm.Stream(ctx, llm.ChatRequest{
		Messages:  sess.Conv.BuildMessages(),
		MaxTokens: e.cfg.LLM.MaxTokens,
	}, func(delta string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fullText += delta
		if cb.OnTextDelta != nil {
			cb.OnTextDelta(delta)
		}
		for _, sentence := range seg.Push(delta) {
			enqueueSentence(sentence)
		}
		if maxChars > 0 && utf8.RuneCountInString(fullText) >= maxChars {
			return errStopGeneration
		}
		return nil
	})
	if llmErr == errStopGeneration {
		llmErr = nil
	}
	if llmErr == nil && ctx.Err() == nil {
		if tail := seg.Flush(); tail != "" {
			enqueueSentence(tail)
		}
	}
	close(jobs)

	if fullText != "" {
		sess.Conv.AddAssistantMessage(fullText)
		if cb.OnTextDone != nil {
			cb.OnTextDone(fullText)
		}
	}

	audioErr := <-audioErrCh
	if llmErr != nil {
		return llmErr
	}
	return audioErr
}

var errStopGeneration = fmt.Errorf("max response length reached")

func (e *Engine) synthesizeSentenceFormatted(
	ctx context.Context,
	text string,
	settings session.Settings,
	onChunk func([]byte) error,
) error {
	voice := settings.Voice
	if voice == "" {
		voice = e.cfg.TTS.DefaultVoice
	}
	req := tts.SynthRequest{
		Text:  text,
		Voice: voice,
	}

	// Fast path: raw MP3 stream directly from edge-tts without decoding.
	if settings.OutputFormat == audio.FormatMP3 {
		return e.tts.SynthesizeStream(ctx, req, onChunk)
	}

	// Decode MP3 -> PCM S16LE on the fly using FFmpeg stdin/stdout pipe.
	sr := settings.OutputSampleRate
	if sr <= 0 {
		sr = e.cfg.Audio.DefaultOutputSampleRate
	}
	ch := settings.OutputChannels
	if ch != 1 && ch != 2 {
		ch = e.cfg.Audio.DefaultChannels
	}

	dec, err := audio.NewStreamingMP3ToPCMDecoder(ctx, e.cfg.Audio.FFmpegBin, sr, ch)
	if err != nil {
		return err
	}
	defer dec.Close()

	var opusEnc *opus.Encoder
	if settings.OutputFormat == audio.FormatOpus {
		bitrate := settings.OpusBitrate
		if bitrate <= 0 {
			bitrate = e.cfg.Audio.OpusBitrate
		}
		opusEnc, err = opus.NewEncoder(opus.Config{
			SampleRate:      sr,
			Channels:        ch,
			Bitrate:         bitrate,
			FrameDurationMS: e.cfg.Audio.OpusFrameDurationMS,
			Application:     e.cfg.Audio.OpusApplication,
		})
		if err != nil {
			return err
		}
		defer opusEnc.Close()
	}

	// Pump PCM out of FFmpeg stdout in parallel with feeding MP3 into stdin.
	readErrCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		var carry []byte
		for {
			n, rerr := dec.Read(buf)
			if n > 0 {
				chunk := append(carry, buf[:n]...)
				if len(chunk)%2 != 0 {
					carry = []byte{chunk[len(chunk)-1]}
					chunk = chunk[:len(chunk)-1]
				} else {
					carry = nil
				}
				if len(chunk) > 0 {
					if opusEnc != nil {
						pkts, eerr := opusEnc.EncodePCM(audio.S16LEBytesToInt16(chunk))
						if eerr != nil {
							readErrCh <- eerr
							return
						}
						for _, pkt := range pkts {
							if cerr := onChunk(pkt); cerr != nil {
								readErrCh <- cerr
								return
							}
						}
					} else {
						cp := make([]byte, len(chunk))
						copy(cp, chunk)
						if cerr := onChunk(cp); cerr != nil {
							readErrCh <- cerr
							return
						}
					}
				}
			}
			if rerr == io.EOF {
				if opusEnc != nil {
					if pkts, ferr := opusEnc.Flush(); ferr == nil {
						for _, pkt := range pkts {
							if cerr := onChunk(pkt); cerr != nil {
								readErrCh <- cerr
								return
							}
						}
					}
				}
				readErrCh <- nil
				return
			}
			if rerr != nil {
				readErrCh <- rerr
				return
			}
		}
	}()

	ttsErr := e.tts.SynthesizeStream(ctx, req, func(mp3Chunk []byte) error {
		_, werr := dec.Write(mp3Chunk)
		return werr
	})
	_ = dec.CloseInput()
	readErr := <-readErrCh
	if ttsErr != nil {
		return ttsErr
	}
	return readErr
}
