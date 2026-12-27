package audio

import (
	"math"
	"testing"
)

func TestPCMConversionsAndResample(t *testing.T) {
	orig := []float32{0, 0.5, -0.5, 1.0, -1.0}
	raw := Float32ToS16LEBytes(orig)
	back := S16LEBytesToFloat32(raw)
	for i := range orig {
		if math.Abs(float64(orig[i]-back[i])) > 0.001 {
			t.Fatalf("sample %d mismatch: got %f want %f", i, back[i], orig[i])
		}
	}

	// 24kHz -> 16kHz resample
	in := make([]float32, 240)
	for i := range in {
		in[i] = float32(math.Sin(2 * math.Pi * 440 * float64(i) / 24000))
	}
	out := ResampleLinear(in, 24000, 16000)
	if len(out) != 160 {
		t.Fatalf("expected 160 samples, got %d", len(out))
	}
}

func TestDownmixAndNormalize(t *testing.T) {
	stereo := []float32{1.0, -1.0, 0.5, 0.5}
	mono := DownmixToMono(stereo, 2)
	if len(mono) != 2 || mono[0] != 0 || mono[1] != 0.5 {
		t.Fatalf("unexpected mono: %#v", mono)
	}
}

func TestRingBufferWrap(t *testing.T) {
	rb := NewRingBuffer(4)
	rb.Write([]float32{1, 2, 3})
	rb.Write([]float32{4, 5})
	got := rb.ReadAll()
	want := []float32{2, 3, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("idx %d: got %v want %v", i, got, want)
		}
	}
}

func TestWAVHeaderStreaming(t *testing.T) {
	hdr := BuildWAVHeader(24000, 1, 0)
	if len(hdr) != 44 || string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		t.Fatalf("invalid WAV header: %q", hdr)
	}
}
