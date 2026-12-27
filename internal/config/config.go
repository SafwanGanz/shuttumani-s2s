package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultMeeraPrompt = "നിങ്ങളുടെ പേര് മീര എന്നാണ്. നിങ്ങൾ വളരെ സ്നേഹവും കുസൃതിയും ഉത്സാഹവും ഉള്ള ഒരു കൂട്ടുകാരിയാണ്. എപ്പോഴും സ്വാഭാവികവും ലളിതവുമായ സംസാരഭാഷാ മലയാളത്തിൽ മാത്രം മറുപടി പറയുക. പുസ്തകമലയാളവും യാന്ത്രികമായ ഭാഷയും ഉപയോഗിക്കരുത്. മറുപടികൾ വളരെ ചെറുതും (1-2 ചെറിയ വാക്യങ്ങൾ) കേൾക്കാൻ ഇമ്പമുള്ളതുമായിരിക്കണം. ഇമോജികൾ, മാർക്ക്ഡൗൺ, നമ്പർ ലിസ്റ്റുകൾ എന്നിവ ഉപയോഗിക്കരുത്."

type Config struct {
	Server       ServerConfig       `yaml:"server"`
	Auth         AuthConfig         `yaml:"auth"`
	Audio        AudioConfig        `yaml:"audio"`
	VAD          VADConfig          `yaml:"vad"`
	STT          STTConfig          `yaml:"stt"`
	LLM          LLMConfig          `yaml:"llm"`
	TTS          TTSConfig          `yaml:"tts"`
	Conversation ConversationConfig `yaml:"conversation"`
	Session      SessionConfig      `yaml:"session"`
}

type ServerConfig struct {
	Host            string        `yaml:"host"`
	Port            int           `yaml:"port"`
	ReadTimeout     time.Duration `yaml:"read_timeout"`
	WriteTimeout    time.Duration `yaml:"write_timeout"`
	IdleTimeout     time.Duration `yaml:"idle_timeout"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	MaxUploadBytes  int64         `yaml:"max_upload_bytes"`
	LogLevel        string        `yaml:"log_level"`
	LogFormat       string        `yaml:"log_format"`
}

type AuthConfig struct {
	Enabled         bool     `yaml:"enabled"`
	APIKeys         []string `yaml:"api_keys"`
	AllowQueryKeyWS bool     `yaml:"allow_query_key_ws"`
	AllowedOrigins  []string `yaml:"allowed_origins"`
	RateLimitRPM    int      `yaml:"rate_limit_rpm"`
	RateLimitBurst  int      `yaml:"rate_limit_burst"`
}

type AudioConfig struct {
	DefaultInputSampleRate  int    `yaml:"default_input_sample_rate"`
	DefaultOutputSampleRate int    `yaml:"default_output_sample_rate"`
	DefaultChannels         int    `yaml:"default_channels"`
	OpusBitrate             int    `yaml:"opus_bitrate"`
	OpusFrameDurationMS     int    `yaml:"opus_frame_duration_ms"`
	OpusApplication         string `yaml:"opus_application"`
	FFmpegBin               string `yaml:"ffmpeg_bin"`
	RingBufferSeconds       int    `yaml:"ring_buffer_seconds"`
}

type VADConfig struct {
	Mode                 string  `yaml:"mode"`
	ModelPath            string  `yaml:"model_path"`
	Threshold            float64 `yaml:"threshold"`
	MinSilenceDurationMS int     `yaml:"min_silence_duration_ms"`
	MinSpeechDurationMS  int     `yaml:"min_speech_duration_ms"`
	MaxSpeechDurationS   int     `yaml:"max_speech_duration_s"`
	WindowSizeSamples    int     `yaml:"window_size_samples"`
}

type STTConfig struct {
	PythonBin      string        `yaml:"python_bin"`
	WorkerScript   string        `yaml:"worker_script"`
	ModelDir       string        `yaml:"model_dir"`
	ModelFile      string        `yaml:"model_file"`
	TokensFile     string        `yaml:"tokens_file"`
	NumThreads     int           `yaml:"num_threads"`
	DecodingMethod string        `yaml:"decoding_method"`
	MaxConcurrent  int           `yaml:"max_concurrent"`
	QueueSize      int           `yaml:"queue_size"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	StartupTimeout time.Duration `yaml:"startup_timeout"`
	Language       string        `yaml:"language"`
}

type LLMConfig struct {
	Managed         bool          `yaml:"managed"`
	Binary          string        `yaml:"binary"`
	ModelPath       string        `yaml:"model_path"`
	BaseURL         string        `yaml:"base_url"`
	ModelName       string        `yaml:"model_name"`
	Threads         int           `yaml:"threads"`
	ContextSize     int           `yaml:"context_size"`
	MaxTokens       int           `yaml:"max_tokens"`
	Temperature     float64       `yaml:"temperature"`
	TopP            float64       `yaml:"top_p"`
	DisableThinking bool          `yaml:"disable_thinking"`
	RequestTimeout  time.Duration `yaml:"request_timeout"`
	MaxConcurrent   int           `yaml:"max_concurrent"`
	QueueSize       int           `yaml:"queue_size"`
}

type TTSConfig struct {
	PythonBin      string        `yaml:"python_bin"`
	WorkerScript   string        `yaml:"worker_script"`
	DefaultVoice   string        `yaml:"default_voice"`
	Rate           string        `yaml:"rate"`
	Pitch          string        `yaml:"pitch"`
	Volume         string        `yaml:"volume"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	StartupTimeout time.Duration `yaml:"startup_timeout"`
	MaxRetries     int           `yaml:"max_retries"`
	RetryBackoffMS int           `yaml:"retry_backoff_ms"`
	MaxConcurrent  int           `yaml:"max_concurrent"`
	QueueSize      int           `yaml:"queue_size"`
	ChunkBytes     int           `yaml:"chunk_bytes"`
}

type ConversationConfig struct {
	PersonalityName  string `yaml:"personality_name"`
	MaxHistoryTurns  int    `yaml:"max_history_turns"`
	MaxContextChars  int    `yaml:"max_context_chars"`
	MaxResponseChars int    `yaml:"max_response_chars"`
	SystemPrompt     string `yaml:"system_prompt"`
}

type SessionConfig struct {
	MaxSessions         int           `yaml:"max_sessions"`
	TTL                 time.Duration `yaml:"ttl"`
	ReapInterval        time.Duration `yaml:"reap_interval"`
	DefaultOutputFormat string        `yaml:"default_output_format"`
	DefaultInputFormat  string        `yaml:"default_input_format"`
	BargeInEnabled      bool          `yaml:"barge_in_enabled"`
	PrefetchSentences   int           `yaml:"prefetch_sentences"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host:            "0.0.0.0",
			Port:            8080,
			ReadTimeout:     30 * time.Second,
			WriteTimeout:    0,
			IdleTimeout:     120 * time.Second,
			ShutdownTimeout: 15 * time.Second,
			MaxUploadBytes:  25 << 20,
			LogLevel:        "info",
			LogFormat:       "json",
		},
		Auth: AuthConfig{
			Enabled:         true,
			AllowedOrigins:  []string{"http://localhost:*", "https://localhost:*"},
			AllowQueryKeyWS: false,
			RateLimitRPM:    120,
			RateLimitBurst:  30,
		},
		Audio: AudioConfig{
			DefaultInputSampleRate:  16000,
			DefaultOutputSampleRate: 24000,
			DefaultChannels:         1,
			OpusBitrate:             30000,
			OpusFrameDurationMS:     20,
			OpusApplication:         "voip",
			FFmpegBin:               "ffmpeg",
			RingBufferSeconds:       15,
		},
		VAD: VADConfig{
			Mode:                 "silero",
			ModelPath:            "models/silero_vad.onnx",
			Threshold:            0.5,
			MinSilenceDurationMS: 550,
			MinSpeechDurationMS:  250,
			MaxSpeechDurationS:   20,
			WindowSizeSamples:    512,
		},
		STT: STTConfig{
			PythonBin:      "python3",
			WorkerScript:   "workers/sherpa-stt/worker.py",
			ModelDir:       "models/indicconformer-ml-int8",
			ModelFile:      "model.int8.onnx",
			TokensFile:     "tokens.txt",
			NumThreads:     2,
			DecodingMethod: "greedy_search",
			MaxConcurrent:  1,
			QueueSize:      8,
			RequestTimeout: 30 * time.Second,
			StartupTimeout: 60 * time.Second,
			Language:       "ml",
		},
		LLM: LLMConfig{
			Managed:         false,
			Binary:          "llama-server",
			ModelPath:       "models/Qwen3-0.6B-Q4_K_M.gguf",
			BaseURL:         "http://127.0.0.1:8081",
			ModelName:       "qwen3-0.6b-q4_k_m",
			Threads:         2,
			ContextSize:     2048,
			MaxTokens:       120,
			Temperature:     0.7,
			TopP:            0.9,
			DisableThinking: true,
			RequestTimeout:  45 * time.Second,
			MaxConcurrent:   1,
			QueueSize:       8,
		},
		TTS: TTSConfig{
			PythonBin:      "python3",
			WorkerScript:   "workers/edge-tts/worker.py",
			DefaultVoice:   "ml-IN-SobhanaNeural",
			Rate:           "+0%",
			Pitch:          "+0Hz",
			Volume:         "+0%",
			RequestTimeout: 20 * time.Second,
			StartupTimeout: 15 * time.Second,
			MaxRetries:     2,
			RetryBackoffMS: 300,
			MaxConcurrent:  2,
			QueueSize:      16,
			ChunkBytes:     4096,
		},
		Conversation: ConversationConfig{
			PersonalityName:  "Meera",
			MaxHistoryTurns:  10,
			MaxContextChars:  3000,
			MaxResponseChars: 320,
			SystemPrompt:     DefaultMeeraPrompt,
		},
		Session: SessionConfig{
			MaxSessions:         16,
			TTL:                 30 * time.Minute,
			ReapInterval:        1 * time.Minute,
			DefaultOutputFormat: "opus",
			DefaultInputFormat:  "pcm_s16le",
			BargeInEnabled:      true,
			PrefetchSentences:   2,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %q: %w", path, err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse config %q: %w", path, err)
		}
	}
	cfg.applyEnv()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyEnv() {
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_HOST")); v != "" {
		c.Server.Host = v
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_PORT")); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			c.Server.Port = p
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_LOG_LEVEL")); v != "" {
		c.Server.LogLevel = v
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_LOG_FORMAT")); v != "" {
		c.Server.LogFormat = v
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_API_KEYS")); v != "" {
		c.Auth.APIKeys = splitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_AUTH_ENABLED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Auth.Enabled = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_ALLOWED_ORIGINS")); v != "" {
		c.Auth.AllowedOrigins = splitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_ALLOW_WS_QUERY_KEY")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Auth.AllowQueryKeyWS = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_LLM_BASE_URL")); v != "" {
		c.LLM.BaseURL = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_STT_PYTHON")); v != "" {
		c.STT.PythonBin = v
	}
	if v := strings.TrimSpace(os.Getenv("SHUTTUMANI_TTS_PYTHON")); v != "" {
		c.TTS.PythonBin = v
	}
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (c *Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port must be 1..65535, got %d", c.Server.Port)
	}
	if c.Audio.DefaultInputSampleRate <= 0 {
		return fmt.Errorf("audio.default_input_sample_rate must be > 0")
	}
	if c.Audio.DefaultOutputSampleRate <= 0 {
		return fmt.Errorf("audio.default_output_sample_rate must be > 0")
	}
	if c.Audio.DefaultChannels != 1 && c.Audio.DefaultChannels != 2 {
		return fmt.Errorf("audio.default_channels must be 1 or 2")
	}
	if c.Audio.OpusBitrate < 6000 || c.Audio.OpusBitrate > 510000 {
		return fmt.Errorf("audio.opus_bitrate must be 6000..510000 bps, got %d", c.Audio.OpusBitrate)
	}
	switch c.Audio.OpusFrameDurationMS {
	case 10, 20, 40, 60:
	default:
		return fmt.Errorf("audio.opus_frame_duration_ms must be 10, 20, 40, or 60")
	}
	if c.VAD.Threshold <= 0 || c.VAD.Threshold >= 1 {
		return fmt.Errorf("vad.threshold must be between 0 and 1 exclusive")
	}
	if c.VAD.Mode != "silero" && c.VAD.Mode != "energy" {
		return fmt.Errorf("vad.mode must be 'silero' or 'energy', got %q", c.VAD.Mode)
	}
	if c.STT.NumThreads < 1 {
		c.STT.NumThreads = 1
	}
	if c.STT.MaxConcurrent < 1 {
		c.STT.MaxConcurrent = 1
	}
	if c.LLM.MaxConcurrent < 1 {
		c.LLM.MaxConcurrent = 1
	}
	if c.TTS.MaxConcurrent < 1 {
		c.TTS.MaxConcurrent = 1
	}
	if c.Session.MaxSessions < 1 {
		return fmt.Errorf("session.max_sessions must be >= 1")
	}
	if c.Auth.Enabled && len(c.Auth.APIKeys) == 0 {
		return fmt.Errorf("auth.enabled is true but no API keys configured (set SHUTTUMANI_API_KEYS or auth.api_keys)")
	}
	return nil
}

func (c *Config) Addr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.Port)
}
