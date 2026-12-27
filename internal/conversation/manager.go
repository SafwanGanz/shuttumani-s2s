package conversation

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/llm"
)

// Manager maintains per-session conversation history with the Meera persona,
// bounded turn count, and character budget to protect 2 vCPU / 4 GB RAM latency.
type Manager struct {
	mu               sync.Mutex
	systemPrompt     string
	speakerID        string
	maxTurns         int
	maxContextChars  int
	maxResponseChars int
	history          []llm.Message
}

func NewManager(cfg config.ConversationConfig, speakerID string) *Manager {
	sp := strings.TrimSpace(cfg.SystemPrompt)
	if sp == "" {
		sp = config.DefaultMeeraPrompt
	}
	maxTurns := cfg.MaxHistoryTurns
	if maxTurns <= 0 {
		maxTurns = 10
	}
	maxCtx := cfg.MaxContextChars
	if maxCtx <= 0 {
		maxCtx = 3000
	}
	maxResp := cfg.MaxResponseChars
	if maxResp <= 0 {
		maxResp = 320
	}
	return &Manager{
		systemPrompt:     sp,
		speakerID:        speakerID,
		maxTurns:         maxTurns,
		maxContextChars:  maxCtx,
		maxResponseChars: maxResp,
	}
}

func (m *Manager) SetSystemPrompt(prompt string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(prompt) != "" {
		m.systemPrompt = strings.TrimSpace(prompt)
	}
}

func (m *Manager) SetSpeakerID(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.speakerID = strings.TrimSpace(id)
}

func (m *Manager) SpeakerID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.speakerID
}

func (m *Manager) MaxResponseChars() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxResponseChars
}

func (m *Manager) AddUserMessage(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.history = append(m.history, llm.Message{Role: "user", Content: text})
	m.trimLocked()
}

func (m *Manager) AddAssistantMessage(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if utf8.RuneCountInString(text) > m.maxResponseChars {
		runes := []rune(text)
		text = string(runes[:m.maxResponseChars])
	}
	m.history = append(m.history, llm.Message{Role: "assistant", Content: text})
	m.trimLocked()
}

// BuildMessages returns system prompt + bounded recent history ready for llama-server.
func (m *Manager) BuildMessages() []llm.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs := make([]llm.Message, 0, len(m.history)+1)
	msgs = append(msgs, llm.Message{Role: "system", Content: m.systemPrompt})
	msgs = append(msgs, m.history...)
	return msgs
}

func (m *Manager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.history = nil
}

func (m *Manager) trimLocked() {
	maxMsgs := m.maxTurns * 2
	if len(m.history) > maxMsgs {
		m.history = m.history[len(m.history)-maxMsgs:]
	}
	total := 0
	for i := len(m.history) - 1; i >= 0; i-- {
		total += len(m.history[i].Content)
		if total > m.maxContextChars && i > 0 {
			m.history = m.history[i:]
			break
		}
	}
}
