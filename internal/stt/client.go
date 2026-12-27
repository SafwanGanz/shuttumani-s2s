package stt

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
)

type Result struct {
	Text       string  `json:"text"`
	DurationMS float64 `json:"duration_ms"`
	Language   string  `json:"language"`
}

type workerResp struct {
	ID         string  `json:"id"`
	Event      string  `json:"event"`
	Text       string  `json:"text"`
	DurationMS float64 `json:"duration_ms"`
	Speech     bool    `json:"speech"`
	Message    string  `json:"message"`
	STTLoaded  bool    `json:"stt_loaded"`
	VADLoaded  bool    `json:"vad_loaded"`
}

// Client manages the persistent sherpa-onnx Malayalam IndicConformer INT8 worker.
// Concurrency is bounded (default 1) to avoid exhausting 2 vCPU / 4 GB RAM.
type Client struct {
	cfg     config.STTConfig
	vadCfg  config.VADConfig
	logger  *slog.Logger
	metrics *monitoring.Metrics

	mu        sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *bufio.Reader
	ready     bool
	vadLoaded bool
	stopping  bool

	ioMu sync.Mutex // Serializes request/response framing (matches max_concurrent=1)
	seq  atomic.Uint64
	sem  chan struct{}
}

func NewClient(cfg config.STTConfig, vadCfg config.VADConfig, logger *slog.Logger, metrics *monitoring.Metrics) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 1
	}
	if cfg.Language == "" {
		cfg.Language = "ml"
	}
	return &Client{
		cfg:     cfg,
		vadCfg:  vadCfg,
		logger:  logger,
		metrics: metrics,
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
	modelPath := filepath.Join(c.cfg.ModelDir, c.cfg.ModelFile)
	tokensPath := filepath.Join(c.cfg.ModelDir, c.cfg.TokensFile)

	args := []string{
		"-u", c.cfg.WorkerScript,
		"--model", modelPath,
		"--tokens", tokensPath,
		"--num-threads", fmt.Sprintf("%d", c.cfg.NumThreads),
		"--decoding-method", c.cfg.DecodingMethod,
	}
	if c.vadCfg.Mode == "silero" && c.vadCfg.ModelPath != "" {
		args = append(args,
			"--vad-model", c.vadCfg.ModelPath,
			"--vad-threshold", fmt.Sprintf("%g", c.vadCfg.Threshold),
			"--vad-min-silence", fmt.Sprintf("%g", float64(c.vadCfg.MinSilenceDurationMS)/1000.0),
			"--vad-min-speech", fmt.Sprintf("%g", float64(c.vadCfg.MinSpeechDurationMS)/1000.0),
			"--vad-window-size", fmt.Sprintf("%d", c.vadCfg.WindowSizeSamples),
		)
	}

	cmd := exec.Command(c.cfg.PythonBin, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("sherpa-stt stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("sherpa-stt stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("sherpa-stt stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return fmt.Errorf("start sherpa-stt worker: %w", err)
	}

	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			c.logger.Debug("sherpa-stt stderr", "line", sc.Text())
		}
	}()

	reader := bufio.NewReaderSize(stdout, 64*1024)
	timeout := c.cfg.StartupTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	readyCh := make(chan workerResp, 1)
	errCh := make(chan error, 1)
	go func() {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			errCh <- err
			return
		}
		var resp workerResp
		if err := json.Unmarshal(line, &resp); err != nil {
			errCh <- fmt.Errorf("parse ready line: %w", err)
			return
		}
		readyCh <- resp
	}()

	select {
	case resp := <-readyCh:
		if resp.Event != "ready" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("sherpa-stt startup error: %s", resp.Message)
		}
		c.cmd = cmd
		c.stdin = stdin
		c.stdout = reader
		c.ready = true
		c.vadLoaded = resp.VADLoaded
		c.logger.Info("sherpa-stt worker ready", "model", modelPath, "vad_loaded", resp.VADLoaded)
		return nil
	case err := <-errCh:
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("sherpa-stt startup failed: %w", err)
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("sherpa-stt startup timed out after %s", timeout)
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return ctx.Err()
	}
}

func (c *Client) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready
}

func (c *Client) VADLoaded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vadLoaded
}

func (c *Client) ensureRunning(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping {
		return errors.New("sherpa-stt client is closed")
	}
	if c.ready {
		return nil
	}
	return c.startLocked(ctx)
}

// Transcribe sends 16 kHz mono float32 PCM samples to the persistent sherpa-onnx
// worker and returns the Malayalam transcript.
func (c *Client) Transcribe(ctx context.Context, samples []float32) (Result, error) {
	if len(samples) == 0 {
		return Result{Language: c.cfg.Language}, nil
	}
	if c.metrics != nil {
		c.metrics.STTQueueSize.Add(1)
		defer c.metrics.STTQueueSize.Add(-1)
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}

	if err := c.ensureRunning(ctx); err != nil {
		return Result{}, err
	}

	payload := float32ToLEBytes(samples)
	id := fmt.Sprintf("stt-%d", c.seq.Add(1))

	t0 := time.Now()
	resp, err := c.roundTrip(ctx, 'T', id, payload)
	if err != nil {
		if c.metrics != nil {
			c.metrics.TotalErrors.Add(1)
		}
		return Result{}, err
	}
	if resp.Event == "error" {
		if c.metrics != nil {
			c.metrics.TotalErrors.Add(1)
		}
		return Result{}, fmt.Errorf("sherpa-stt error: %s", resp.Message)
	}
	if c.metrics != nil {
		c.metrics.STTLatency.Observe(time.Since(t0))
	}
	return Result{
		Text:       resp.Text,
		DurationMS: resp.DurationMS,
		Language:   c.cfg.Language,
	}, nil
}

// CheckSpeech scores a 16 kHz mono float32 window with Silero VAD in the worker.
func (c *Client) CheckSpeech(ctx context.Context, window []float32) (bool, error) {
	if !c.Ready() || !c.VADLoaded() {
		return false, errors.New("silero vad not ready")
	}
	payload := float32ToLEBytes(window)
	id := fmt.Sprintf("vad-%d", c.seq.Add(1))
	resp, err := c.roundTrip(ctx, 'V', id, payload)
	if err != nil {
		return false, err
	}
	if resp.Event == "error" {
		return false, fmt.Errorf("silero vad error: %s", resp.Message)
	}
	return resp.Speech, nil
}

func (c *Client) roundTrip(ctx context.Context, cmdByte byte, id string, payload []byte) (workerResp, error) {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	if c.stdin == nil || c.stdout == nil {
		return workerResp{}, errors.New("sherpa-stt worker not connected")
	}

	idBytes := []byte(id)
	var hdr [9]byte
	hdr[0] = cmdByte
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(idBytes)))
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(payload)))

	if _, err := c.stdin.Write(hdr[:]); err != nil {
		c.markDisconnected()
		return workerResp{}, fmt.Errorf("write header: %w", err)
	}
	if len(idBytes) > 0 {
		if _, err := c.stdin.Write(idBytes); err != nil {
			c.markDisconnected()
			return workerResp{}, fmt.Errorf("write id: %w", err)
		}
	}
	if len(payload) > 0 {
		if _, err := c.stdin.Write(payload); err != nil {
			c.markDisconnected()
			return workerResp{}, fmt.Errorf("write payload: %w", err)
		}
	}

	timeout := c.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type lineRes struct {
		line []byte
		err  error
	}
	ch := make(chan lineRes, 1)
	go func() {
		l, err := c.stdout.ReadBytes('\n')
		ch <- lineRes{line: l, err: err}
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			c.markDisconnected()
			return workerResp{}, fmt.Errorf("read response: %w", res.err)
		}
		var resp workerResp
		if err := json.Unmarshal(res.line, &resp); err != nil {
			return workerResp{}, fmt.Errorf("decode response: %w", err)
		}
		return resp, nil
	case <-reqCtx.Done():
		return workerResp{}, reqCtx.Err()
	}
}

func (c *Client) markDisconnected() {
	c.mu.Lock()
	c.ready = false
	c.vadLoaded = false
	c.mu.Unlock()
}

func (c *Client) Close() error {
	c.mu.Lock()
	c.stopping = true
	c.ready = false
	cmd := c.cmd
	stdin := c.stdin
	c.mu.Unlock()

	if stdin != nil {
		var hdr [9]byte
		hdr[0] = 'Q'
		_, _ = stdin.Write(hdr[:])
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

func float32ToLEBytes(samples []float32) []byte {
	out := make([]byte, len(samples)*4)
	for i, s := range samples {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(s))
	}
	return out
}
