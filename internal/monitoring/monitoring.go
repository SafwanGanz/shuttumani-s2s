package monitoring

import (
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type LatencyStat struct {
	Count   int64   `json:"count"`
	LastMS  float64 `json:"last_ms"`
	AvgMS   float64 `json:"avg_ms"`
	MinMS   float64 `json:"min_ms"`
	MaxMS   float64 `json:"max_ms"`
	sumMS   float64
	mu      sync.Mutex
}

func (l *LatencyStat) Observe(d time.Duration) {
	ms := float64(d.Microseconds()) / 1000.0
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Count == 0 || ms < l.MinMS {
		l.MinMS = ms
	}
	if ms > l.MaxMS {
		l.MaxMS = ms
	}
	l.Count++
	l.LastMS = ms
	l.sumMS += ms
	l.AvgMS = l.sumMS / float64(l.Count)
}

type LatencySnapshot struct {
	Count  int64   `json:"count"`
	LastMS float64 `json:"last_ms"`
	AvgMS  float64 `json:"avg_ms"`
	MinMS  float64 `json:"min_ms"`
	MaxMS  float64 `json:"max_ms"`
}

func (l *LatencyStat) Snapshot() LatencySnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return LatencySnapshot{
		Count:  l.Count,
		LastMS: round2(l.LastMS),
		AvgMS:  round2(l.AvgMS),
		MinMS:  round2(l.MinMS),
		MaxMS:  round2(l.MaxMS),
	}
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

type Metrics struct {
	startedAt time.Time

	ActiveSessions atomic.Int64
	TotalRequests  atomic.Int64
	TotalErrors    atomic.Int64
	STTQueueSize   atomic.Int64
	LLMQueueSize   atomic.Int64
	TTSQueueSize   atomic.Int64

	STTLatency            LatencyStat
	LLMFirstTokenLatency  LatencyStat
	TTSFirstAudioLatency  LatencyStat
	TotalFirstAudioLatency LatencyStat
}

func NewMetrics() *Metrics {
	return &Metrics{
		startedAt: time.Now(),
	}
}

type Snapshot struct {
	UptimeSeconds          int64           `json:"uptime_seconds"`
	ActiveSessions         int64           `json:"active_sessions"`
	TotalRequests          int64           `json:"total_requests"`
	TotalErrors            int64           `json:"total_errors"`
	Queues                 QueueSnapshot   `json:"queues"`
	Latency                AllLatencies    `json:"latency"`
	Memory                 MemorySnapshot  `json:"memory"`
	Runtime                RuntimeSnapshot `json:"runtime"`
}

type QueueSnapshot struct {
	STT int64 `json:"stt"`
	LLM int64 `json:"llm"`
	TTS int64 `json:"tts"`
}

type AllLatencies struct {
	STT            LatencySnapshot `json:"stt"`
	LLMFirstToken  LatencySnapshot `json:"llm_first_token"`
	TTSFirstAudio  LatencySnapshot `json:"tts_first_audio"`
	TotalFirstAudio LatencySnapshot `json:"total_first_audio"`
}

type MemorySnapshot struct {
	AllocMB      float64 `json:"alloc_mb"`
	TotalAllocMB float64 `json:"total_alloc_mb"`
	SysMB        float64 `json:"sys_mb"`
	HeapInuseMB  float64 `json:"heap_inuse_mb"`
	NumGC        uint32  `json:"num_gc"`
}

type RuntimeSnapshot struct {
	Goroutines int `json:"goroutines"`
	NumCPU     int `json:"num_cpu"`
}

func (m *Metrics) Snapshot() Snapshot {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	const mb = 1024.0 * 1024.0
	return Snapshot{
		UptimeSeconds:  int64(time.Since(m.startedAt).Seconds()),
		ActiveSessions: m.ActiveSessions.Load(),
		TotalRequests:  m.TotalRequests.Load(),
		TotalErrors:    m.TotalErrors.Load(),
		Queues: QueueSnapshot{
			STT: m.STTQueueSize.Load(),
			LLM: m.LLMQueueSize.Load(),
			TTS: m.TTSQueueSize.Load(),
		},
		Latency: AllLatencies{
			STT:             m.STTLatency.Snapshot(),
			LLMFirstToken:   m.LLMFirstTokenLatency.Snapshot(),
			TTSFirstAudio:   m.TTSFirstAudioLatency.Snapshot(),
			TotalFirstAudio: m.TotalFirstAudioLatency.Snapshot(),
		},
		Memory: MemorySnapshot{
			AllocMB:      round2(float64(mem.Alloc) / mb),
			TotalAllocMB: round2(float64(mem.TotalAlloc) / mb),
			SysMB:        round2(float64(mem.Sys) / mb),
			HeapInuseMB:  round2(float64(mem.HeapInuse) / mb),
			NumGC:        mem.NumGC,
		},
		Runtime: RuntimeSnapshot{
			Goroutines: runtime.NumGoroutine(),
			NumCPU:     runtime.NumCPU(),
		},
	}
}

func NewLogger(levelStr, format string) *slog.Logger {
	var level slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(format, "text") {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}
