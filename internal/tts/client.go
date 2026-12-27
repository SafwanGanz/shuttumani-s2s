package tts

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
)

type SynthRequest struct {
	Text   string
	Voice  string
	Rate   string
	Pitch  string
	Volume string
}

type Voice struct {
	Name         string `json:"name"`
	Gender       string `json:"gender"`
	Locale       string `json:"locale"`
	FriendlyName string `json:"friendly_name"`
}

// Client manages a persistent asynchronous Python edge-tts worker process.
// Audio chunks are streamed as raw binary MP3 frames (no base64, no temp files).
type Client struct {
	cfg     config.TTSConfig
	logger  *slog.Logger
	metrics *monitoring.Metrics

	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	ready    bool
	stopping bool

	writeMu sync.Mutex
	reqMu   sync.Mutex
	pending map[string]*activeReq
	seq     atomic.Uint64
	sem     chan struct{}
}

type activeReq struct {
	audioCh chan []byte
	doneCh  chan error
	closed  atomic.Bool
	voiceCh chan []Voice
}

type frameEvent struct {
	Event   string  `json:"event"`
	Message string  `json:"message,omitempty"`
	Voices  []Voice `json:"voices,omitempty"`
	Bytes   int     `json:"bytes,omitempty"`
}

func NewClient(cfg config.TTSConfig, logger *slog.Logger, metrics *monitoring.Metrics) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 1
	}
	if cfg.DefaultVoice == "" {
		cfg.DefaultVoice = "ml-IN-SobhanaNeural"
	}
	return &Client{
		cfg:     cfg,
		logger:  logger,
		metrics: metrics,
		pending: make(map[string]*activeReq),
		sem:     make(chan struct{}, cfg.MaxConcurrent),
	}
}

func (c *Client) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready {
		return nil
	}
	return c.startLocked(ctx)
}

func (c *Client) startLocked(ctx context.Context) error {
	cmd := exec.Command(c.cfg.PythonBin, "-u", c.cfg.WorkerScript)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("edge-tts stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("edge-tts stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("edge-tts stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return fmt.Errorf("start edge-tts worker: %w", err)
	}

	c.cmd = cmd
	c.stdin = stdin
	c.stdout = bufio.NewReaderSize(stdout, 64*1024)
	c.ready = false

	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			c.logger.Debug("edge-tts stderr", "line", sc.Text())
		}
	}()

	// Wait for the initial "ready" JSON frame.
	timeout := c.cfg.StartupTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	readyCh := make(chan error, 1)
	go func() {
		ft, _, payload, err := readFrame(c.stdout)
		if err != nil {
			readyCh <- err
			return
		}
		if ft != 'J' {
			readyCh <- fmt.Errorf("expected ready JSON frame, got %q", ft)
			return
		}
		var ev frameEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			readyCh <- fmt.Errorf("decode ready frame: %w", err)
			return
		}
		if ev.Event != "ready" {
			readyCh <- fmt.Errorf("unexpected startup event %q: %s", ev.Event, ev.Message)
			return
		}
		readyCh <- nil
	}()

	select {
	case err := <-readyCh:
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("edge-tts startup failed: %w", err)
		}
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("edge-tts startup timed out after %s", timeout)
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return ctx.Err()
	}

	c.ready = true
	go c.readLoop(c.stdout, cmd)
	c.logger.Info("edge-tts worker ready", "voice", c.cfg.DefaultVoice)
	return nil
}

func (c *Client) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready
}

func (c *Client) readLoop(r *bufio.Reader, cmd *exec.Cmd) {
	var loopErr error
	for {
		ft, reqID, payload, err := readFrame(r)
		if err != nil {
			loopErr = err
			break
		}
		c.reqMu.Lock()
		req := c.pending[reqID]
		c.reqMu.Unlock()
		if req == nil {
			// Stale/cancelled chunk: discard silently.
			continue
		}
		switch ft {
		case 'A':
			if !req.closed.Load() {
				cp := make([]byte, len(payload))
				copy(cp, payload)
				select {
				case req.audioCh <- cp:
				default:
					// Apply gentle backpressure via blocking send only if not closed.
					req.audioCh <- cp
				}
			}
		case 'J':
			var ev frameEvent
			if err := json.Unmarshal(payload, &ev); err != nil {
				continue
			}
			switch ev.Event {
			case "done":
				c.finishReq(reqID, req, nil)
			case "cancelled":
				c.finishReq(reqID, req, context.Canceled)
			case "error":
				c.finishReq(reqID, req, fmt.Errorf("edge-tts error: %s", ev.Message))
			case "voices":
				if req.voiceCh != nil {
					select {
					case req.voiceCh <- ev.Voices:
					default:
					}
				}
				c.finishReq(reqID, req, nil)
			}
		}
	}

	c.mu.Lock()
	if c.cmd == cmd {
		c.ready = false
	}
	stopping := c.stopping
	c.mu.Unlock()

	_ = cmd.Wait()
	if !stopping {
		c.logger.Warn("edge-tts worker exited unexpectedly", "err", loopErr)
	}

	c.reqMu.Lock()
	for id, req := range c.pending {
		delete(c.pending, id)
		if req.closed.CompareAndSwap(false, true) {
			close(req.audioCh)
			req.doneCh <- fmt.Errorf("edge-tts worker disconnected: %w", loopErr)
			close(req.doneCh)
		}
	}
	c.reqMu.Unlock()
}

func (c *Client) finishReq(id string, req *activeReq, err error) {
	c.reqMu.Lock()
	delete(c.pending, id)
	c.reqMu.Unlock()
	if req.closed.CompareAndSwap(false, true) {
		close(req.audioCh)
		req.doneCh <- err
		close(req.doneCh)
	}
}

func (c *Client) ensureRunning(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping {
		return errors.New("edge-tts client is closed")
	}
	if c.ready {
		return nil
	}
	return c.startLocked(ctx)
}

func (c *Client) sendCmd(payload map[string]any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.stdin == nil {
		return errors.New("edge-tts stdin closed")
	}
	_, err = c.stdin.Write(data)
	return err
}

// SynthesizeStream streams raw MP3 chunks into onChunk as they arrive from edge-tts.
// Supports cancellation via ctx and bounded retries with exponential backoff.
func (c *Client) SynthesizeStream(ctx context.Context, req SynthRequest, onChunk func([]byte) error) error {
	if req.Voice == "" {
		req.Voice = c.cfg.DefaultVoice
	}
	if req.Rate == "" {
		req.Rate = c.cfg.Rate
	}
	if req.Pitch == "" {
		req.Pitch = c.cfg.Pitch
	}
	if req.Volume == "" {
		req.Volume = c.cfg.Volume
	}

	if c.metrics != nil {
		c.metrics.TTSQueueSize.Add(1)
		defer c.metrics.TTSQueueSize.Add(-1)
	}

	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	maxRetries := c.cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	backoff := time.Duration(c.cfg.RetryBackoffMS) * time.Millisecond
	if backoff <= 0 {
		backoff = 300 * time.Millisecond
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.ensureRunning(ctx); err != nil {
			lastErr = err
			if attempt < maxRetries {
				select {
				case <-time.After(backoff * time.Duration(1<<attempt)):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return lastErr
		}

		emittedAny := false
		err := c.synthesizeOnce(ctx, req, func(b []byte) error {
			emittedAny = true
			return onChunk(b)
		})
		if err == nil {
			return nil
		}
		// Never retry after audio bytes were already sent to the client or on cancellation.
		if emittedAny || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		lastErr = err
		if c.metrics != nil {
			c.metrics.TotalErrors.Add(1)
		}
		if attempt < maxRetries {
			c.logger.Warn("retrying edge-tts synthesis", "attempt", attempt+1, "err", err)
			select {
			case <-time.After(backoff * time.Duration(1<<attempt)):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return lastErr
}

func (c *Client) synthesizeOnce(ctx context.Context, req SynthRequest, onChunk func([]byte) error) error {
	timeout := c.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	id := fmt.Sprintf("tts-%d", c.seq.Add(1))
	ar := &activeReq{
		audioCh: make(chan []byte, 32),
		doneCh:  make(chan error, 1),
	}
	c.reqMu.Lock()
	c.pending[id] = ar
	c.reqMu.Unlock()

	if err := c.sendCmd(map[string]any{
		"id":     id,
		"cmd":    "synthesize",
		"text":   req.Text,
		"voice":  req.Voice,
		"rate":   req.Rate,
		"pitch":  req.Pitch,
		"volume": req.Volume,
	}); err != nil {
		c.finishReq(id, ar, err)
		return err
	}

	started := time.Now()
	firstAudio := true

	for {
		select {
		case chunk, ok := <-ar.audioCh:
			if !ok {
				if err := <-ar.doneCh; err != nil {
					return err
				}
				return nil
			}
			if firstAudio {
				firstAudio = false
				if c.metrics != nil {
					c.metrics.TTSFirstAudioLatency.Observe(time.Since(started))
				}
			}
			if err := onChunk(chunk); err != nil {
				_ = c.sendCmd(map[string]any{"id": id, "cmd": "cancel"})
				c.reqMu.Lock()
				delete(c.pending, id)
				c.reqMu.Unlock()
				return err
			}
		case <-reqCtx.Done():
			_ = c.sendCmd(map[string]any{"id": id, "cmd": "cancel"})
			c.reqMu.Lock()
			delete(c.pending, id)
			c.reqMu.Unlock()
			return reqCtx.Err()
		}
	}
}

// DefaultVoices returns known Malayalam neural voices without requiring a network round-trip.
func DefaultVoices() []Voice {
	return []Voice{
		{
			Name:         "ml-IN-SobhanaNeural",
			Gender:       "Female",
			Locale:       "ml-IN",
			FriendlyName: "Microsoft Sobhana Online (Natural) - Malayalam (India)",
		},
		{
			Name:         "ml-IN-MidhunNeural",
			Gender:       "Male",
			Locale:       "ml-IN",
			FriendlyName: "Microsoft Midhun Online (Natural) - Malayalam (India)",
		},
	}
}

func (c *Client) Close() error {
	c.mu.Lock()
	c.stopping = true
	c.ready = false
	cmd := c.cmd
	stdin := c.stdin
	c.mu.Unlock()

	if stdin != nil {
		_ = c.sendCmd(map[string]any{"cmd": "shutdown"})
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
	return nil
}

func readFrame(r *bufio.Reader) (byte, string, []byte, error) {
	var hdr [9]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, "", nil, err
	}
	ft := hdr[0]
	idLen := binary.BigEndian.Uint32(hdr[1:5])
	payloadLen := binary.BigEndian.Uint32(hdr[5:9])
	if idLen > 1024 || payloadLen > 16*1024*1024 {
		return 0, "", nil, fmt.Errorf("invalid frame sizes id=%d payload=%d", idLen, payloadLen)
	}
	idBuf := make([]byte, idLen)
	if idLen > 0 {
		if _, err := io.ReadFull(r, idBuf); err != nil {
			return 0, "", nil, err
		}
	}
	payload := make([]byte, payloadLen)
	if payloadLen > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, "", nil, err
		}
	}
	return ft, string(idBuf), payload, nil
}
