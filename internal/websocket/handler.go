package websocket

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shuttumani/shuttumani-s2s/internal/audio"
	"github.com/shuttumani/shuttumani-s2s/internal/auth"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/pipeline"
	"github.com/shuttumani/shuttumani-s2s/internal/session"
	"github.com/shuttumani/shuttumani-s2s/internal/stt"
	"github.com/shuttumani/shuttumani-s2s/internal/vad"
)

// Handler serves full-duplex real-time Malayalam voice sessions on WS /v1/realtime.
// Audio frames use binary WebSocket messages (never base64 JSON).
// Control events use JSON WebSocket text messages.
type Handler struct {
	cfg      *config.Config
	auth     *auth.Authenticator
	sessions *session.Store
	engine   *pipeline.Engine
	stt      *stt.Client
	logger   *slog.Logger
	upgrader websocket.Upgrader
	respSeq  atomic.Uint64
}

func NewHandler(
	cfg *config.Config,
	authenticator *auth.Authenticator,
	sessions *session.Store,
	engine *pipeline.Engine,
	sttClient *stt.Client,
	logger *slog.Logger,
) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handler{
		cfg:      cfg,
		auth:     authenticator,
		sessions: sessions,
		engine:   engine,
		stt:      sttClient,
		logger:   logger,
	}
	h.upgrader = websocket.Upgrader{
		ReadBufferSize:  16 * 1024,
		WriteBufferSize: 16 * 1024,
		CheckOrigin: func(r *http.Request) bool {
			return h.auth.CheckOrigin(r.Header.Get("Origin"))
		},
	}
	return h
}

type controlEvent struct {
	Type    string          `json:"type"`
	Session *sessionPayload `json:"session,omitempty"`
	Text    string          `json:"text,omitempty"`
}

type sessionPayload struct {
	ID               string `json:"id,omitempty"`
	InputFormat      string `json:"input_format,omitempty"`
	InputSampleRate  int    `json:"input_sample_rate,omitempty"`
	InputChannels    int    `json:"input_channels,omitempty"`
	OutputFormat     string `json:"output_format,omitempty"`
	OutputSampleRate int    `json:"output_sample_rate,omitempty"`
	OutputChannels   int    `json:"output_channels,omitempty"`
	OpusBitrate      int    `json:"opus_bitrate,omitempty"`
	Voice            string `json:"voice,omitempty"`
	SystemPrompt     string `json:"system_prompt,omitempty"`
	SpeakerID        string `json:"speaker_id,omitempty"`
	BargeInEnabled   *bool  `json:"barge_in_enabled,omitempty"`
}

type safeConn struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (sc *safeConn) WriteJSON(v any) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	_ = sc.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return sc.conn.WriteJSON(v)
}

func (sc *safeConn) WriteBinary(data []byte) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	_ = sc.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return sc.conn.WriteMessage(websocket.BinaryMessage, data)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.auth.CheckOrigin(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !h.auth.AllowRequest(r) {
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if h.auth.Enabled() {
		key := h.auth.ExtractKey(r, true)
		if key == "" || !h.auth.ValidateKey(key) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	sess, err := h.sessions.Create()
	if err != nil {
		http.Error(w, "max sessions reached", http.StatusServiceUnavailable)
		return
	}
	defer h.sessions.Delete(sess.ID)

	rawConn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.logger.Warn("websocket upgrade failed", "err", err)
		return
	}
	defer rawConn.Close()
	conn := &safeConn{conn: rawConn}

	var scorer vad.SpeechScorer
	if h.stt != nil {
		scorer = h.stt
	}
	detector := vad.NewDetector(h.cfg.VAD, scorer)

	connCtx, cancelConn := context.WithCancel(r.Context())
	defer cancelConn()

	// Emit session.created
	_ = conn.WriteJSON(map[string]any{
		"type":    "session.created",
		"session": sessPayloadFromSettings(sess.ID, sess.Settings()),
	})

	startResponse := func(userSamples []float32, userText string) {
		respID := fmt.Sprintf("resp_%d", h.respSeq.Add(1))
		respCtx := sess.BeginResponse(connCtx, respID)

		go func() {
			defer sess.FinishResponse(respID)
			_ = conn.WriteJSON(map[string]any{
				"type":        "response.created",
				"response_id": respID,
			})

			cb := pipeline.Callbacks{
				OnTranscript: func(text string) {
					_ = conn.WriteJSON(map[string]any{
						"type": "conversation.item.created",
						"role": "user",
						"text": text,
					})
				},
				OnTextDelta: func(delta string) {
					_ = conn.WriteJSON(map[string]any{
						"type":        "response.text.delta",
						"response_id": respID,
						"delta":       delta,
					})
				},
				OnTextDone: func(full string) {
					_ = conn.WriteJSON(map[string]any{
						"type":        "response.text.done",
						"response_id": respID,
						"text":        full,
					})
				},
				OnAudioChunk: func(chunk []byte) error {
					if respCtx.Err() != nil {
						return respCtx.Err()
					}
					return conn.WriteBinary(chunk)
				},
				OnAudioDone: func() {
					_ = conn.WriteJSON(map[string]any{
						"type":        "response.audio.done",
						"response_id": respID,
					})
				},
			}

			var runErr error
			if len(userSamples) > 0 {
				runErr = h.engine.TranscribeAndRespond(respCtx, sess, userSamples, cb)
			} else if userText != "" {
				cb.OnTranscript(userText)
				runErr = h.engine.RespondToText(respCtx, sess, userText, time.Now(), cb)
			}
			if runErr != nil && respCtx.Err() == nil {
				h.logger.Error("pipeline turn failed", "session", sess.ID, "resp", respID, "err", runErr)
				_ = conn.WriteJSON(map[string]any{
					"type":        "error",
					"response_id": respID,
					"code":        "pipeline_error",
					"message":     runErr.Error(),
				})
			}
		}()
	}

	rawConn.SetReadLimit(4 << 20)
	for {
		msgType, data, err := rawConn.ReadMessage()
		if err != nil {
			break
		}
		sess.Touch()

		if msgType == websocket.BinaryMessage {
			// Incoming raw audio frame -> normalize to 16 kHz mono -> ring buffer -> VAD
			st := sess.Settings()
			samples, nerr := audio.NormalizeTo16kMono(data, st.InputFormat, st.InputSampleRate, st.InputChannels)
			if nerr != nil {
				_ = conn.WriteJSON(map[string]any{
					"type":    "error",
					"code":    "audio_format_error",
					"message": nerr.Error(),
				})
				continue
			}
			sess.Ring.Write(samples)
			events := detector.Process(connCtx, samples)
			for _, ev := range events {
				switch ev.Type {
				case vad.EventSpeechStarted:
					_ = conn.WriteJSON(map[string]any{"type": "input_audio.speech_started"})
					if st.BargeInEnabled && sess.ActiveResponseID() != "" {
						cancelled := sess.CancelResponse()
						_ = conn.WriteJSON(map[string]any{
							"type":        "response.cancelled",
							"response_id": cancelled,
							"reason":      "barge_in",
						})
					}
				case vad.EventSpeechStopped:
					_ = conn.WriteJSON(map[string]any{"type": "input_audio.speech_stopped"})
					if len(ev.Samples) > 0 {
						startResponse(ev.Samples, "")
					}
				}
			}
			continue
		}

		// JSON control message
		var ev controlEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			_ = conn.WriteJSON(map[string]any{
				"type":    "error",
				"code":    "invalid_json",
				"message": "Invalid control message JSON.",
			})
			continue
		}

		switch ev.Type {
		case "session.update":
			if ev.Session != nil {
				updated := sess.UpdateSettings(func(st *session.Settings) {
					if ev.Session.InputFormat != "" {
						if f, err := audio.ParseFormat(ev.Session.InputFormat); err == nil {
							st.InputFormat = f
						}
					}
					if ev.Session.InputSampleRate > 0 {
						st.InputSampleRate = ev.Session.InputSampleRate
					}
					if ev.Session.InputChannels == 1 || ev.Session.InputChannels == 2 {
						st.InputChannels = ev.Session.InputChannels
					}
					if ev.Session.OutputFormat != "" {
						if f, err := audio.ParseFormat(ev.Session.OutputFormat); err == nil {
							st.OutputFormat = f
						}
					}
					if ev.Session.OutputSampleRate > 0 && audio.ValidSampleRate(ev.Session.OutputSampleRate) {
						st.OutputSampleRate = ev.Session.OutputSampleRate
					}
					if ev.Session.OutputChannels == 1 || ev.Session.OutputChannels == 2 {
						st.OutputChannels = ev.Session.OutputChannels
					}
					if ev.Session.OpusBitrate >= 6000 && ev.Session.OpusBitrate <= 510000 {
						st.OpusBitrate = ev.Session.OpusBitrate
					}
					if ev.Session.Voice != "" {
						st.Voice = ev.Session.Voice
					}
					if ev.Session.SystemPrompt != "" {
						st.SystemPrompt = ev.Session.SystemPrompt
					}
					if ev.Session.SpeakerID != "" {
						st.SpeakerID = ev.Session.SpeakerID
					}
					if ev.Session.BargeInEnabled != nil {
						st.BargeInEnabled = *ev.Session.BargeInEnabled
					}
				})
				_ = conn.WriteJSON(map[string]any{
					"type":    "session.updated",
					"session": sessPayloadFromSettings(sess.ID, updated),
				})
			}

		case "input_audio.commit":
			samples := detector.Flush()
			if len(samples) == 0 {
				samples = sess.Ring.ReadAll()
			} else {
				sess.Ring.Reset()
			}
			if len(samples) > 0 {
				startResponse(samples, "")
			}

		case "conversation.item.created":
			if ev.Text != "" {
				startResponse(nil, ev.Text)
			}

		case "conversation.reset":
			sess.CancelResponse()
			sess.Conv.Reset()
			detector.Reset()
			sess.Ring.Reset()
			_ = conn.WriteJSON(map[string]any{"type": "conversation.reset"})

		case "response.cancel":
			cancelled := sess.CancelResponse()
			_ = conn.WriteJSON(map[string]any{
				"type":        "response.cancelled",
				"response_id": cancelled,
				"reason":      "client_cancel",
			})

		case "response.playback.completed":
			_ = conn.WriteJSON(map[string]any{"type": "response.playback.ack"})

		default:
			_ = conn.WriteJSON(map[string]any{
				"type":    "error",
				"code":    "unknown_event",
				"message": fmt.Sprintf("Unknown event type: %q", ev.Type),
			})
		}
	}
}

func sessPayloadFromSettings(id string, st session.Settings) sessionPayload {
	barge := st.BargeInEnabled
	return sessionPayload{
		ID:               id,
		InputFormat:      string(st.InputFormat),
		InputSampleRate:  st.InputSampleRate,
		InputChannels:    st.InputChannels,
		OutputFormat:     string(st.OutputFormat),
		OutputSampleRate: st.OutputSampleRate,
		OutputChannels:   st.OutputChannels,
		OpusBitrate:      st.OpusBitrate,
		Voice:            st.Voice,
		SpeakerID:        st.SpeakerID,
		BargeInEnabled:   &barge,
	}
}
