package pipeline

import (
	"strings"
	"unicode/utf8"
)

// SentenceSegmenter accumulates streaming LLM text tokens and emits complete
// spoken sentences as early as possible so the first sentence can be sent to
// Edge TTS while the LLM is still generating subsequent sentences.
type SentenceSegmenter struct {
	buf           strings.Builder
	maxFirstChars int
	emitted       int
}

func NewSentenceSegmenter() *SentenceSegmenter {
	return &SentenceSegmenter{
		maxFirstChars: 18,
	}
}

// Push adds a token delta and returns any complete sentences ready for TTS.
func (s *SentenceSegmenter) Push(delta string) []string {
	if delta == "" {
		return nil
	}
	s.buf.WriteString(delta)
	var out []string

	for {
		cur := s.buf.String()
		clauseLimit := s.maxFirstChars
		if s.emitted > 0 {
			clauseLimit = 40
		}
		idx := findBoundary(cur, clauseLimit)
		if idx < 0 {
			break
		}
		seg := strings.TrimSpace(cur[:idx])
		rest := strings.TrimLeft(cur[idx:], " \t\r\n")
		s.buf.Reset()
		s.buf.WriteString(rest)
		if seg != "" {
			s.emitted++
			out = append(out, seg)
		}
	}
	return out
}

// Flush returns any remaining text at the end of the LLM stream.
func (s *SentenceSegmenter) Flush() string {
	seg := strings.TrimSpace(s.buf.String())
	s.buf.Reset()
	return seg
}

func findBoundary(text string, maxClauseChars int) int {
	runeCount := 0
	for i, r := range text {
		runeCount++
		byteEnd := i + utf8.RuneLen(r)
		switch r {
		case '.', '?', '!', '\n', '।', '॥':
			// Emit immediately if there is actual content before the terminator.
			if runeCount >= 3 {
				return byteEnd
			}
		case ',', ';', ':':
			// For very responsive first-audio latency, split long clauses.
			if runeCount >= maxClauseChars {
				return byteEnd
			}
		}
	}
	return -1
}
