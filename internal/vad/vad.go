package vad

import (
	"context"

	"github.com/shuttumani/shuttumani-s2s/internal/audio"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
)

// EventType describes endpoint transitions emitted by the VAD state machine.
type EventType int

const (
	EventNone EventType = iota
	EventSpeechStarted
	EventSpeechStopped
)

type Event struct {
	Type    EventType
	Samples []float32 // Complete utterance (16 kHz mono) when Type == EventSpeechStopped
}

// SpeechScorer returns true if a 16 kHz mono float32 window contains speech.
type SpeechScorer interface {
	CheckSpeech(ctx context.Context, window []float32) (bool, error)
}

// Detector tracks speech/silence state over incoming 16 kHz mono windows and
// emits SpeechStarted / SpeechStopped events with configurable endpointing.
type Detector struct {
	cfg    config.VADConfig
	scorer SpeechScorer

	windowSize       int
	minSpeechFrames  int
	minSilenceFrames int
	maxSpeechSamples int

	pending        []float32
	speechBuf      []float32
	inSpeech       bool
	speechFrames   int
	silenceFrames  int
	energyFallback bool
}

func NewDetector(cfg config.VADConfig, scorer SpeechScorer) *Detector {
	ws := cfg.WindowSizeSamples
	if ws <= 0 {
		ws = 512 // 32 ms @ 16 kHz
	}
	frameMS := float64(ws) * 1000.0 / 16000.0
	minSpeech := int(float64(cfg.MinSpeechDurationMS) / frameMS)
	if minSpeech < 1 {
		minSpeech = 1
	}
	minSilence := int(float64(cfg.MinSilenceDurationMS) / frameMS)
	if minSilence < 1 {
		minSilence = 1
	}
	maxSamples := cfg.MaxSpeechDurationS * 16000
	if maxSamples <= 0 {
		maxSamples = 20 * 16000
	}
	return &Detector{
		cfg:              cfg,
		scorer:           scorer,
		windowSize:       ws,
		minSpeechFrames:  minSpeech,
		minSilenceFrames: minSilence,
		maxSpeechSamples: maxSamples,
		energyFallback:   cfg.Mode == "energy" || scorer == nil,
	}
}

// Process feeds new 16 kHz mono float32 samples into the detector and returns
// any speech start/stop events triggered.
func (d *Detector) Process(ctx context.Context, samples []float32) []Event {
	d.pending = append(d.pending, samples...)
	var events []Event

	for len(d.pending) >= d.windowSize {
		win := make([]float32, d.windowSize)
		copy(win, d.pending[:d.windowSize])
		d.pending = d.pending[d.windowSize:]

		isSpeech := d.scoreWindow(ctx, win)
		if isSpeech {
			d.silenceFrames = 0
			d.speechFrames++
			d.speechBuf = append(d.speechBuf, win...)

			if !d.inSpeech && d.speechFrames >= d.minSpeechFrames {
				d.inSpeech = true
				events = append(events, Event{Type: EventSpeechStarted})
			}
			if d.inSpeech && len(d.speechBuf) >= d.maxSpeechSamples {
				utt := d.flushUtterance()
				events = append(events, Event{Type: EventSpeechStopped, Samples: utt})
			}
		} else {
			if d.inSpeech {
				d.speechBuf = append(d.speechBuf, win...)
				d.silenceFrames++
				if d.silenceFrames >= d.minSilenceFrames {
					utt := d.flushUtterance()
					events = append(events, Event{Type: EventSpeechStopped, Samples: utt})
				}
			} else {
				d.speechFrames = 0
				// Keep a tiny pre-roll of 1 window so utterance starts are not clipped.
				if len(d.speechBuf) > d.windowSize*2 {
					d.speechBuf = d.speechBuf[len(d.speechBuf)-d.windowSize:]
				} else {
					d.speechBuf = append(d.speechBuf, win...)
				}
			}
		}
	}
	return events
}

// Flush forces completion of any buffered speech (e.g. on input_audio.commit).
func (d *Detector) Flush() []float32 {
	if len(d.pending) > 0 {
		d.speechBuf = append(d.speechBuf, d.pending...)
		d.pending = d.pending[:0]
	}
	return d.flushUtterance()
}

func (d *Detector) Reset() {
	d.pending = d.pending[:0]
	d.speechBuf = d.speechBuf[:0]
	d.inSpeech = false
	d.speechFrames = 0
	d.silenceFrames = 0
}

func (d *Detector) flushUtterance() []float32 {
	if len(d.speechBuf) == 0 {
		d.Reset()
		return nil
	}
	utt := make([]float32, len(d.speechBuf))
	copy(utt, d.speechBuf)
	d.Reset()
	return utt
}

func (d *Detector) scoreWindow(ctx context.Context, win []float32) bool {
	if !d.energyFallback && d.scorer != nil {
		if ok, err := d.scorer.CheckSpeech(ctx, win); err == nil {
			return ok
		}
	}
	// Lightweight RMS energy fallback (threshold scaled from 0..1 to typical speech RMS).
	rms := audio.RMS(win)
	energyThresh := d.cfg.Threshold * 0.04
	return rms >= energyThresh
}
