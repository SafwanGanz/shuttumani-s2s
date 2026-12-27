package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/audio"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/conversation"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
)

var ErrMaxSessions = errors.New("maximum active sessions reached")

type Settings struct {
	InputFormat      audio.Format `json:"input_format"`
	InputSampleRate  int          `json:"input_sample_rate"`
	InputChannels    int          `json:"input_channels"`
	OutputFormat     audio.Format `json:"output_format"`
	OutputSampleRate int          `json:"output_sample_rate"`
	OutputChannels   int          `json:"output_channels"`
	OpusBitrate      int          `json:"opus_bitrate"`
	Voice            string       `json:"voice"`
	SystemPrompt     string       `json:"system_prompt,omitempty"`
	SpeakerID        string       `json:"speaker_id,omitempty"`
	BargeInEnabled   bool         `json:"barge_in_enabled"`
}

type Session struct {
	ID        string
	CreatedAt time.Time

	mu           sync.Mutex
	lastActive   time.Time
	settings     Settings
	cancelResp   context.CancelFunc
	activeRespID string
	Conv         *conversation.Manager
	Ring         *audio.RingBuffer
}

func (s *Session) Touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func (s *Session) LastActive() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActive
}

func (s *Session) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

func (s *Session) UpdateSettings(fn func(*Settings)) Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.settings)
	if s.settings.SystemPrompt != "" {
		s.Conv.SetSystemPrompt(s.settings.SystemPrompt)
	}
	if s.settings.SpeakerID != "" {
		s.Conv.SetSpeakerID(s.settings.SpeakerID)
	}
	s.lastActive = time.Now()
	return s.settings
}

// BeginResponse cancels any in-flight response (barge-in) and registers a new one.
func (s *Session) BeginResponse(parent context.Context, respID string) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelResp != nil {
		s.cancelResp()
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancelResp = cancel
	s.activeRespID = respID
	s.lastActive = time.Now()
	return ctx
}

// CancelResponse aborts the current response if active. Returns the cancelled ID.
func (s *Session) CancelResponse() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.activeRespID
	if s.cancelResp != nil {
		s.cancelResp()
		s.cancelResp = nil
	}
	s.activeRespID = ""
	return id
}

// FinishResponse clears the active response if it matches respID.
func (s *Session) FinishResponse(respID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeRespID == respID {
		if s.cancelResp != nil {
			s.cancelResp()
			s.cancelResp = nil
		}
		s.activeRespID = ""
	}
}

func (s *Session) ActiveResponseID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeRespID
}

// Store manages active sessions with capacity limits and TTL expiration.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*Session
	cfg      *config.Config
	metrics  *monitoring.Metrics
	stopCh   chan struct{}
}

func NewStore(cfg *config.Config, metrics *monitoring.Metrics) *Store {
	s := &Store{
		sessions: make(map[string]*Session),
		cfg:      cfg,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
	}
	go s.reapLoop()
	return s
}

func (st *Store) Create() (*Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.sessions) >= st.cfg.Session.MaxSessions {
		return nil, ErrMaxSessions
	}
	inFmt, err := audio.ParseFormat(st.cfg.Session.DefaultInputFormat)
	if err != nil {
		inFmt = audio.FormatPCMS16LE
	}
	outFmt, err := audio.ParseFormat(st.cfg.Session.DefaultOutputFormat)
	if err != nil {
		outFmt = audio.FormatOpus
	}
	id := newID("sess")
	now := time.Now()
	sess := &Session{
		ID:         id,
		CreatedAt:  now,
		lastActive: now,
		settings: Settings{
			InputFormat:      inFmt,
			InputSampleRate:  st.cfg.Audio.DefaultInputSampleRate,
			InputChannels:    1,
			OutputFormat:     outFmt,
			OutputSampleRate: st.cfg.Audio.DefaultOutputSampleRate,
			OutputChannels:   st.cfg.Audio.DefaultChannels,
			OpusBitrate:      st.cfg.Audio.OpusBitrate,
			Voice:            st.cfg.TTS.DefaultVoice,
			BargeInEnabled:   st.cfg.Session.BargeInEnabled,
		},
		Conv: conversation.NewManager(st.cfg.Conversation, ""),
		Ring: audio.NewRingBuffer(st.cfg.Audio.RingBufferSeconds * 16000),
	}
	st.sessions[id] = sess
	if st.metrics != nil {
		st.metrics.ActiveSessions.Store(int64(len(st.sessions)))
	}
	return sess, nil
}

func (st *Store) Delete(id string) {
	st.mu.Lock()
	sess, ok := st.sessions[id]
	if ok {
		delete(st.sessions, id)
	}
	count := len(st.sessions)
	st.mu.Unlock()

	if ok {
		sess.CancelResponse()
	}
	if st.metrics != nil {
		st.metrics.ActiveSessions.Store(int64(count))
	}
}

func (st *Store) Close() {
	close(st.stopCh)
	st.mu.Lock()
	for id, s := range st.sessions {
		s.CancelResponse()
		delete(st.sessions, id)
	}
	st.mu.Unlock()
	if st.metrics != nil {
		st.metrics.ActiveSessions.Store(0)
	}
}

func (st *Store) reapLoop() {
	interval := st.cfg.Session.ReapInterval
	if interval <= 0 {
		interval = time.Minute
	}
	ttl := st.cfg.Session.TTL
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			cutoff := time.Now().Add(-ttl)
			var expired []string
			st.mu.Lock()
			for id, s := range st.sessions {
				if s.LastActive().Before(cutoff) {
					expired = append(expired, id)
				}
			}
			st.mu.Unlock()
			for _, id := range expired {
				st.Delete(id)
			}
		case <-st.stopCh:
			return
		}
	}
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
