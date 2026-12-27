//go:build cgo

package opus

import (
	"math"
	"testing"
)

func TestEncodeDecodeRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	enc, err := NewEncoder(cfg)
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()

	dec, err := NewDecoder(cfg.SampleRate, cfg.Channels)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	defer dec.Close()

	// Generate 60 ms of a 440 Hz sine wave at 24 kHz (3 frames of 480 samples).
	total := cfg.FrameSize() * 3
	pcm := make([]int16, total)
	for i := range pcm {
		pcm[i] = int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(cfg.SampleRate)))
	}
	packets, err := enc.EncodePCM(pcm)
	if err != nil {
		t.Fatalf("EncodePCM: %v", err)
	}
	if len(packets) != 3 {
		t.Fatalf("expected 3 opus packets, got %d", len(packets))
	}
	for i, pkt := range packets {
		if len(pkt) == 0 {
			t.Fatalf("packet %d is empty", i)
		}
		decoded, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("Decode packet %d: %v", i, err)
		}
		if len(decoded) != cfg.FrameSize() {
			t.Fatalf("packet %d decoded len %d != %d", i, len(decoded), cfg.FrameSize())
		}
	}
}
