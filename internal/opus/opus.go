//go:build cgo

package opus

/*
#cgo pkg-config: opus
#include <opus.h>

static int go_opus_set_bitrate(OpusEncoder *enc, opus_int32 bitrate) {
    return opus_encoder_ctl(enc, OPUS_SET_BITRATE(bitrate));
}
*/
import "C"

import (
	"fmt"
	"sync"
)

const MaxPacketBytes = 4000

// Config controls libopus encoding parameters.
type Config struct {
	SampleRate      int    // 8000, 12000, 16000, 24000, or 48000
	Channels        int    // 1 or 2
	Bitrate         int    // bits per second, default 30000 (30 kbps)
	FrameDurationMS int    // 10, 20, 40, or 60
	Application     string // "voip" or "audio"
}

func DefaultConfig() Config {
	return Config{
		SampleRate:      24000,
		Channels:        1,
		Bitrate:         30000,
		FrameDurationMS: 20,
		Application:     "voip",
	}
}

func (c Config) FrameSize() int {
	return c.SampleRate * c.FrameDurationMS / 1000
}

// Encoder wraps a libopus OpusEncoder instance with frame buffering so callers
// can push arbitrarily sized PCM S16LE chunks and receive exact 20 ms Opus packets.
type Encoder struct {
	mu        sync.Mutex
	enc       *C.OpusEncoder
	cfg       Config
	frameSize int
	pending   []int16
	outBuf    []byte
	closed    bool
}

func NewEncoder(cfg Config) (*Encoder, error) {
	switch cfg.SampleRate {
	case 8000, 12000, 16000, 24000, 48000:
	default:
		return nil, fmt.Errorf("opus: unsupported sample rate %d", cfg.SampleRate)
	}
	if cfg.Channels != 1 && cfg.Channels != 2 {
		return nil, fmt.Errorf("opus: unsupported channel count %d", cfg.Channels)
	}
	if cfg.Bitrate <= 0 {
		cfg.Bitrate = 30000
	}
	if cfg.FrameDurationMS <= 0 {
		cfg.FrameDurationMS = 20
	}
	app := C.int(C.OPUS_APPLICATION_VOIP)
	if cfg.Application == "audio" {
		app = C.int(C.OPUS_APPLICATION_AUDIO)
	}

	var errCode C.int
	enc := C.opus_encoder_create(C.opus_int32(cfg.SampleRate), C.int(cfg.Channels), app, &errCode)
	if errCode != C.OPUS_OK || enc == nil {
		return nil, fmt.Errorf("opus_encoder_create failed: %s", C.GoString(C.opus_strerror(errCode)))
	}

	e := &Encoder{
		enc:       enc,
		cfg:       cfg,
		frameSize: cfg.FrameSize(),
		outBuf:    make([]byte, MaxPacketBytes),
	}
	if err := e.SetBitrate(cfg.Bitrate); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// SetBitrate updates the encoder target bitrate in bits per second.
func (e *Encoder) SetBitrate(bitrate int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.enc == nil {
		return fmt.Errorf("opus encoder closed")
	}
	rc := C.go_opus_set_bitrate(e.enc, C.opus_int32(bitrate))
	if rc != C.OPUS_OK {
		return fmt.Errorf("opus set bitrate: %s", C.GoString(C.opus_strerror(rc)))
	}
	e.cfg.Bitrate = bitrate
	return nil
}

func (e *Encoder) FrameSize() int {
	return e.frameSize
}

func (e *Encoder) Config() Config {
	return e.cfg
}

// EncodePCM appends int16 PCM samples and encodes every complete frame into an
// independent Opus packet. Remaining samples are buffered for the next call.
func (e *Encoder) EncodePCM(samples []int16) ([][]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.enc == nil {
		return nil, fmt.Errorf("opus encoder closed")
	}
	if len(samples) == 0 {
		return nil, nil
	}
	e.pending = append(e.pending, samples...)
	frameSamples := e.frameSize * e.cfg.Channels
	var packets [][]byte
	for len(e.pending) >= frameSamples {
		pkt, err := e.encodeFrameLocked(e.pending[:frameSamples])
		if err != nil {
			return packets, err
		}
		packets = append(packets, pkt)
		e.pending = e.pending[frameSamples:]
	}
	return packets, nil
}

// Flush zero-pads any remaining buffered samples to a full frame and encodes it.
func (e *Encoder) Flush() ([][]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.enc == nil || len(e.pending) == 0 {
		return nil, nil
	}
	frameSamples := e.frameSize * e.cfg.Channels
	padded := make([]int16, frameSamples)
	copy(padded, e.pending)
	e.pending = e.pending[:0]
	pkt, err := e.encodeFrameLocked(padded)
	if err != nil {
		return nil, err
	}
	return [][]byte{pkt}, nil
}

func (e *Encoder) encodeFrameLocked(frame []int16) ([]byte, error) {
	n := C.opus_encode(
		e.enc,
		(*C.opus_int16)(&frame[0]),
		C.int(e.frameSize),
		(*C.uchar)(&e.outBuf[0]),
		C.opus_int32(len(e.outBuf)),
	)
	if n < 0 {
		return nil, fmt.Errorf("opus_encode failed: %s", C.GoString(C.opus_strerror(n)))
	}
	pkt := make([]byte, int(n))
	copy(pkt, e.outBuf[:int(n)])
	return pkt, nil
}

func (e *Encoder) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.enc != nil {
		C.opus_encoder_destroy(e.enc)
		e.enc = nil
	}
	e.pending = nil
}

// Decoder wraps a libopus OpusDecoder instance.
type Decoder struct {
	mu       sync.Mutex
	dec      *C.OpusDecoder
	cfg      Config
	maxFrame int
	closed   bool
}

func NewDecoder(sampleRate, channels int) (*Decoder, error) {
	var errCode C.int
	dec := C.opus_decoder_create(C.opus_int32(sampleRate), C.int(channels), &errCode)
	if errCode != C.OPUS_OK || dec == nil {
		return nil, fmt.Errorf("opus_decoder_create failed: %s", C.GoString(C.opus_strerror(errCode)))
	}
	return &Decoder{
		dec:      dec,
		cfg:      Config{SampleRate: sampleRate, Channels: channels},
		maxFrame: sampleRate * 120 / 1000, // 120 ms max Opus packet
	}, nil
}

func (d *Decoder) Decode(packet []byte) ([]int16, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.dec == nil {
		return nil, fmt.Errorf("opus decoder closed")
	}
	if len(packet) == 0 {
		return nil, nil
	}
	out := make([]int16, d.maxFrame*d.cfg.Channels)
	n := C.opus_decode(
		d.dec,
		(*C.uchar)(&packet[0]),
		C.opus_int32(len(packet)),
		(*C.opus_int16)(&out[0]),
		C.int(d.maxFrame),
		0,
	)
	if n < 0 {
		return nil, fmt.Errorf("opus_decode failed: %s", C.GoString(C.opus_strerror(n)))
	}
	return out[:int(n)*d.cfg.Channels], nil
}

func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.dec != nil {
		C.opus_decoder_destroy(d.dec)
		d.dec = nil
	}
}
