package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	Model       string    `json:"model,omitempty"`
	Messages    []Message `json:"messages"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
	TopP        *float64  `json:"top_p,omitempty"`
	Stream      bool      `json:"stream,omitempty"`
}

type ChatResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int     `json:"index"`
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

// Client talks to a persistent llama.cpp llama-server process over HTTP
// (/v1/chat/completions) with streaming SSE tokens and optional process supervision.
type Client struct {
	cfg     config.LLMConfig
	logger  *slog.Logger
	metrics *monitoring.Metrics
	http    *http.Client
	sem     chan struct{}

	mu  sync.Mutex
	cmd *exec.Cmd
}

func NewClient(cfg config.LLMConfig, logger *slog.Logger, metrics *monitoring.Metrics) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 1
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Client{
		cfg:     cfg,
		logger:  logger,
		metrics: metrics,
		http:    &http.Client{},
		sem:     make(chan struct{}, cfg.MaxConcurrent),
	}
}

// Start optionally spawns llama-server when cfg.Managed == true.
func (c *Client) Start(ctx context.Context) error {
	if !c.cfg.Managed {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd != nil && c.cmd.Process != nil {
		return nil
	}
	hostPort := strings.TrimPrefix(strings.TrimPrefix(c.cfg.BaseURL, "http://"), "https://")
	host := "127.0.0.1"
	port := "8081"
	if idx := strings.LastIndex(hostPort, ":"); idx > 0 {
		host = hostPort[:idx]
		port = hostPort[idx+1:]
	}
	args := []string{
		"-m", c.cfg.ModelPath,
		"--host", host,
		"--port", port,
		"-t", fmt.Sprintf("%d", c.cfg.Threads),
		"-c", fmt.Sprintf("%d", c.cfg.ContextSize),
		"--no-webui",
	}
	cmd := exec.Command(c.cfg.Binary, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start llama-server: %w", err)
	}
	c.cmd = cmd
	c.logger.Info("managed llama-server started", "pid", cmd.Process.Pid, "model", c.cfg.ModelPath)
	return nil
}

// Ready checks llama-server /health endpoint.
func (c *Client) Ready(ctx context.Context) bool {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.cfg.BaseURL+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Complete runs a non-streaming chat completion.
func (c *Client) Complete(ctx context.Context, req ChatRequest) (string, error) {
	var b strings.Builder
	err := c.Stream(ctx, req, func(delta string) error {
		b.WriteString(delta)
		return nil
	})
	return b.String(), err
}

// Stream sends a streaming request to llama-server /v1/chat/completions and
// invokes onDelta for each generated text token, stripping any <think>...</think> blocks.
func (c *Client) Stream(ctx context.Context, req ChatRequest, onDelta func(string) error) error {
	if c.metrics != nil {
		c.metrics.LLMQueueSize.Add(1)
		defer c.metrics.LLMQueueSize.Add(-1)
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	timeout := c.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = c.cfg.MaxTokens
	}
	temp := c.cfg.Temperature
	if req.Temperature != nil {
		temp = *req.Temperature
	}
	topP := c.cfg.TopP
	if req.TopP != nil {
		topP = *req.TopP
	}
	model := req.Model
	if model == "" {
		model = c.cfg.ModelName
	}

	payload := map[string]any{
		"model":       model,
		"messages":    req.Messages,
		"max_tokens":  maxTokens,
		"temperature": temp,
		"top_p":       topP,
		"stream":      true,
	}
	if c.cfg.DisableThinking {
		payload["chat_template_kwargs"] = map[string]any{
			"enable_thinking": false,
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.cfg.BaseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	started := time.Now()
	resp, err := c.http.Do(httpReq)
	if err != nil {
		if c.metrics != nil {
			c.metrics.TotalErrors.Add(1)
		}
		return fmt.Errorf("llm request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		if c.metrics != nil {
			c.metrics.TotalErrors.Add(1)
		}
		return fmt.Errorf("llm returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)

	firstToken := true
	stripper := &thinkStripper{}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		rawDelta := chunk.Choices[0].Delta.Content
		if rawDelta == "" {
			continue
		}
		clean := stripper.Push(rawDelta)
		if clean == "" {
			continue
		}
		if firstToken {
			firstToken = false
			if c.metrics != nil {
				c.metrics.LLMFirstTokenLatency.Observe(time.Since(started))
			}
		}
		if err := onDelta(clean); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("llm stream read: %w", err)
	}
	if tail := stripper.Flush(); tail != "" {
		return onDelta(tail)
	}
	return nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	cmd := c.cmd
	c.cmd = nil
	c.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	return nil
}

// thinkStripper defensively removes <think>...</think> blocks if a Qwen3 template emits them.
type thinkStripper struct {
	inThink bool
	buf     strings.Builder
}

func (t *thinkStripper) Push(s string) string {
	t.buf.WriteString(s)
	var out strings.Builder
	for {
		cur := t.buf.String()
		if t.inThink {
			end := strings.Index(cur, "</think>")
			if end < 0 {
				// Keep only tail in case closing tag spans chunks.
				if len(cur) > 8 {
					t.buf.Reset()
					t.buf.WriteString(cur[len(cur)-8:])
				}
				break
			}
			t.inThink = false
			t.buf.Reset()
			t.buf.WriteString(cur[end+len("</think>"):])
			continue
		}
		start := strings.Index(cur, "<think>")
		if start < 0 {
			// Check for partial "<think>" prefix at end.
			keep := partialTagLen(cur, "<think>")
			if keep > 0 {
				out.WriteString(cur[:len(cur)-keep])
				t.buf.Reset()
				t.buf.WriteString(cur[len(cur)-keep:])
			} else {
				out.WriteString(cur)
				t.buf.Reset()
			}
			break
		}
		out.WriteString(cur[:start])
		t.inThink = true
		t.buf.Reset()
		t.buf.WriteString(cur[start+len("<think>"):])
	}
	return out.String()
}

func (t *thinkStripper) Flush() string {
	if t.inThink {
		t.buf.Reset()
		return ""
	}
	s := t.buf.String()
	t.buf.Reset()
	return s
}

func partialTagLen(s, tag string) int {
	max := len(tag) - 1
	if max > len(s) {
		max = len(s)
	}
	for n := max; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
