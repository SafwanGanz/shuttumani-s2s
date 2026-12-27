package pipeline

import (
	"testing"
)

func TestSentenceSegmenterMalayalam(t *testing.T) {
	seg := NewSentenceSegmenter()
	var got []string
	got = append(got, seg.Push("ഹായ്! ")...)
	got = append(got, seg.Push("എനിക്ക് വളരെ സന്തോഷമുണ്ട്.")...)
	got = append(got, seg.Push(" ഇന്ന് എങ്ങനെയുണ്ട്?")...)
	if tail := seg.Flush(); tail != "" {
		got = append(got, tail)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 sentences, got %d: %#v", len(got), got)
	}
	if got[0] != "ഹായ്!" {
		t.Fatalf("unexpected first sentence: %q", got[0])
	}
}
