package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/audio"
	"github.com/shuttumani/shuttumani-s2s/internal/auth"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/llm"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
	"github.com/shuttumani/shuttumani-s2s/internal/opus"
	"github.com/shuttumani/shuttumani-s2s/internal/stt"
	"github.com/shuttumani/shuttumani-s2s/internal/tts"
)

type Server struct {
	cfg     *config.Config
	auth    *auth.Authenticator
	stt     *stt.Client
	llm     *llm.Client
	tts     *tts.Client
	metrics *monitoring.Metrics
	logger  *slog.Logger
	ws      http.Handler
}

func NewServer(
	cfg *config.Config,
	authenticator *auth.Authenticator,
	sttClient *stt.Client,
	llmClient *llm.Client,
	ttsClient *tts.Client,
	metrics *monitoring.Metrics,
	logger *slog.Logger,
	wsHandler http.Handler,
) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		cfg:     cfg,
		auth:    authenticator,
		stt:     sttClient,
		llm:     llmClient,
		tts:     ttsClient,
		metrics: metrics,
		logger:  logger,
		ws:      wsHandler,
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated liveness & readiness probes
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /ready", s.handleReady)

	// Local testing web playground (static HTML, zero build step)
	fs := http.FileServer(http.Dir("playground"))
	mux.Handle("GET /playground/", http.StripPrefix("/playground/", fs))
	mux.HandleFunc("GET /playground", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/playground/", http.StatusFound)
	})

	// Authenticated REST API
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /v1/models", s.handleModels)
	apiMux.HandleFunc("GET /v1/voices", s.handleVoices)
	apiMux.HandleFunc("GET /metrics", s.handleMetrics)
	apiMux.HandleFunc("POST /v1/audio/transcriptions", s.handleTranscriptions)
	apiMux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	apiMux.HandleFunc("POST /v1/audio/speech", s.handleSpeech)

	protected := s.auth.Middleware(apiMux)
	mux.Handle("/v1/models", protected)
	mux.Handle("/v1/voices", protected)
	mux.Handle("/metrics", protected)
	mux.Handle("/v1/audio/transcriptions", protected)
	mux.Handle("/v1/chat/completions", protected)
	mux.Handle("/v1/audio/speech", protected)

	// WebSocket endpoint handles its own Bearer/origin auth before upgrading.
	if s.ws != nil {
		mux.Handle("/v1/realtime", s.ws)
	}

	return s.loggingMiddleware(mux)
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if s.metrics != nil {
			s.metrics.TotalRequests.Add(1)
		}
		next.ServeHTTP(w, r)
		s.logger.Debug("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"duration_ms", float64(time.Since(start).Microseconds())/1000.0,
		)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"service": "shuttumani-s2s",
	})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	sttReady := s.stt != nil && s.stt.Ready()
	llmReady := s.llm != nil && s.llm.Ready(r.Context())
	ttsReady := s.tts != nil && s.tts.Ready()
	overall := sttReady && llmReady && ttsReady
	code := http.StatusOK
	status := "ready"
	if !overall {
		code = http.StatusServiceUnavailable
		status = "degraded"
	}
	writeJSON(w, code, map[string]any{
		"status": status,
		"components": map[string]bool{
			"stt": sttReady,
			"llm": llmReady,
			"tts": ttsReady,
		},
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, s.metrics.Snapshot())
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []map[string]any{
			{
				"id":       s.cfg.LLM.ModelName,
				"object":   "model",
				"created":  now,
				"owned_by": "local-llama.cpp",
				"type":     "llm",
			},
			{
				"id":       "indicconformer-ml-int8",
				"object":   "model",
				"created":  now,
				"owned_by": "local-sherpa-onnx",
				"type":     "stt",
				"language": "ml",
			},
			{
				"id":       "silero-vad",
				"object":   "model",
				"created":  now,
				"owned_by": "local-sherpa-onnx",
				"type":     "vad",
			},
			{
				"id":       "edge-tts",
				"object":   "model",
				"created":  now,
				"owned_by": "microsoft-edge-tts-unofficial",
				"type":     "tts",
				"voice":    s.cfg.TTS.DefaultVoice,
			},
		},
	})
}

func (s *Server) handleVoices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"default_voice": s.cfg.TTS.DefaultVoice,
		"notice":        "Edge TTS is an unofficial online service; availability and rate limits are not guaranteed.",
		"voices":        tts.DefaultVoices(),
	})
}

func (s *Server) handleTranscriptions(w http.ResponseWriter, r *http.Request) {
	if s.stt == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "stt_unavailable", "STT service is not configured.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Server.MaxUploadBytes)

	var audioBytes []byte
	var filename string
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(s.cfg.Server.MaxUploadBytes); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_upload", "Failed to parse multipart form upload.")
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "missing_file", "Multipart field 'file' is required.")
			return
		}
		defer file.Close()
		filename = hdr.Filename
		audioBytes, err = io.ReadAll(file)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "read_failed", "Failed to read uploaded audio.")
			return
		}
	} else {
		var err error
		audioBytes, err = io.ReadAll(r.Body)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "read_failed", "Failed to read request body.")
			return
		}
	}

	if len(audioBytes) == 0 {
		writeAPIError(w, http.StatusBadRequest, "empty_audio", "Uploaded audio is empty.")
		return
	}

	var samples []float32
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".pcm" || strings.Contains(ct, "audio/pcm") {
		raw, err := audio.NormalizeTo16kMono(audioBytes, audio.FormatPCMS16LE, 16000, 1)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "decode_failed", err.Error())
			return
		}
		samples = raw
	} else {
		pcm16k, err := audio.TranscodeToPCM16kMono(r.Context(), s.cfg.Audio.FFmpegBin, bytes.NewReader(audioBytes))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "decode_failed", "Failed to decode uploaded audio file.")
			s.logger.Warn("transcription decode failed", "err", err)
			return
		}
		samples = audio.S16LEBytesToFloat32(pcm16k)
	}

	res, err := s.stt.Transcribe(r.Context(), samples)
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "stt_failed", "Speech recognition failed.")
		s.logger.Error("stt failed", "err", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text":        res.Text,
		"language":    res.Language,
		"duration_ms": res.DurationMS,
	})
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if s.llm == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "llm_unavailable", "LLM service is not configured.")
		return
	}
	var req llm.ChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body.")
		return
	}
	if len(req.Messages) == 0 {
		writeAPIError(w, http.StatusBadRequest, "missing_messages", "At least one message is required.")
		return
	}
	if req.Model == "" {
		req.Model = s.cfg.LLM.ModelName
	}

	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()

	if !req.Stream {
		text, err := s.llm.Complete(r.Context(), req)
		if err != nil {
			writeAPIError(w, http.StatusBadGateway, "llm_failed", "LLM completion failed.")
			s.logger.Error("llm completion failed", "err", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      id,
			"object":  "chat.completion",
			"created": created,
			"model":   req.Model,
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]string{
						"role":    "assistant",
						"content": text,
					},
					"finish_reason": "stop",
				},
			},
		})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, http.StatusInternalServerError, "streaming_unsupported", "Streaming is not supported by this response writer.")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	writeSSE := func(payload any) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	err := s.llm.Stream(r.Context(), req, func(delta string) error {
		writeSSE(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   req.Model,
			"choices": []map[string]any{
				{
					"index": 0,
					"delta": map[string]string{"content": delta},
				},
			},
		})
		return nil
	})
	if err != nil {
		s.logger.Error("llm stream error", "err", err)
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

type speechRequest struct {
	Input          string `json:"input"`
	Voice          string `json:"voice"`
	ResponseFormat string `json:"response_format"`
	SampleRate     int    `json:"sample_rate"`
	Channels       int    `json:"channels"`
	Bitrate        int    `json:"bitrate"`
	Rate           string `json:"rate"`
	Pitch          string `json:"pitch"`
	Volume         string `json:"volume"`
	Stream         *bool  `json:"stream"`
}

func (s *Server) handleSpeech(w http.ResponseWriter, r *http.Request) {
	if s.tts == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "tts_unavailable", "TTS service is not configured.")
		return
	}
	var req speechRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "Invalid JSON request body.")
		return
	}
	text := strings.TrimSpace(req.Input)
	if text == "" {
		writeAPIError(w, http.StatusBadRequest, "missing_input", "Field 'input' is required.")
		return
	}
	formatStr := req.ResponseFormat
	if formatStr == "" {
		formatStr = "mp3"
	}
	format, err := audio.ParseFormat(formatStr)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_format", err.Error())
		return
	}
	sr := req.SampleRate
	if sr <= 0 {
		sr = s.cfg.Audio.DefaultOutputSampleRate
	}
	ch := req.Channels
	if ch == 0 {
		ch = 1
	}
	if ch != 1 && ch != 2 {
		writeAPIError(w, http.StatusBadRequest, "invalid_channels", "channels must be 1 or 2")
		return
	}
	voice := req.Voice
	if voice == "" {
		voice = s.cfg.TTS.DefaultVoice
	}
	synthReq := tts.SynthRequest{
		Text:   text,
		Voice:  voice,
		Rate:   req.Rate,
		Pitch:  req.Pitch,
		Volume: req.Volume,
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", audio.ContentType(format))
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Audio-Format", string(format))
	w.Header().Set("X-Audio-Sample-Rate", fmt.Sprintf("%d", sr))
	w.Header().Set("X-Audio-Channels", fmt.Sprintf("%d", ch))

	// Fast streaming MP3 path (zero buffering, zero FFmpeg overhead).
	if format == audio.FormatMP3 {
		err = s.tts.SynthesizeStream(r.Context(), synthReq, func(chunk []byte) error {
			if _, werr := w.Write(chunk); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		})
		if err != nil {
			s.logger.Error("tts mp3 stream failed", "err", err)
		}
		return
	}

	// For WAV, PCM, and Opus, stream Edge TTS MP3 through FFmpeg into PCM S16LE.
	dec, err := audio.NewStreamingMP3ToPCMDecoder(r.Context(), s.cfg.Audio.FFmpegBin, sr, ch)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decoder_error", "Failed to start audio decoder.")
		return
	}
	defer dec.Close()

	var opusEnc *opus.Encoder
	if format == audio.FormatOpus {
		bitrate := req.Bitrate
		if bitrate <= 0 {
			bitrate = s.cfg.Audio.OpusBitrate
		}
		opusEnc, err = opus.NewEncoder(opus.Config{
			SampleRate:      sr,
			Channels:        ch,
			Bitrate:         bitrate,
			FrameDurationMS: s.cfg.Audio.OpusFrameDurationMS,
			Application:     s.cfg.Audio.OpusApplication,
		})
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "opus_error", err.Error())
			return
		}
		defer opusEnc.Close()
		w.Header().Set("X-Opus-Bitrate", fmt.Sprintf("%d", bitrate))
		w.Header().Set("X-Opus-Frame-Duration-MS", fmt.Sprintf("%d", s.cfg.Audio.OpusFrameDurationMS))
		// Raw length-prefixed Opus packets stream without waiting for full synthesis.
		w.Header().Set("Content-Type", "application/octet-stream")
	}

	if format == audio.FormatWAV {
		// Streaming RIFF header with unknown length (0xFFFFFFFF) so audio starts immediately.
		_, _ = w.Write(audio.BuildWAVHeader(sr, ch, 0))
		if flusher != nil {
			flusher.Flush()
		}
	}

	writeErrCh := make(chan error, 1)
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
							writeErrCh <- eerr
							return
						}
						for _, pkt := range pkts {
							// 2-byte big-endian length prefix per Opus packet for HTTP streaming
							var lenHdr [2]byte
							lenHdr[0] = byte(len(pkt) >> 8)
							lenHdr[1] = byte(len(pkt))
							if _, werr := w.Write(lenHdr[:]); werr != nil {
								writeErrCh <- werr
								return
							}
							if _, werr := w.Write(pkt); werr != nil {
								writeErrCh <- werr
								return
							}
						}
					} else {
						if _, werr := w.Write(chunk); werr != nil {
							writeErrCh <- werr
							return
						}
					}
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
			if rerr == io.EOF {
				if opusEnc != nil {
					if pkts, ferr := opusEnc.Flush(); ferr == nil {
						for _, pkt := range pkts {
							var lenHdr [2]byte
							lenHdr[0] = byte(len(pkt) >> 8)
							lenHdr[1] = byte(len(pkt))
							_, _ = w.Write(lenHdr[:])
							_, _ = w.Write(pkt)
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
				}
				writeErrCh <- nil
				return
			}
			if rerr != nil {
				writeErrCh <- rerr
				return
			}
		}
	}()

	ttsErr := s.tts.SynthesizeStream(r.Context(), synthReq, func(mp3Chunk []byte) error {
		_, werr := dec.Write(mp3Chunk)
		return werr
	})
	_ = dec.CloseInput()
	_ = <-writeErrCh
	if ttsErr != nil {
		s.logger.Error("tts formatted stream failed", "format", format, "err", ttsErr)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}
