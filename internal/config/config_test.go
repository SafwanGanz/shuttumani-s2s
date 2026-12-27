package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultAndEnv(t *testing.T) {
	t.Setenv("SHUTTUMANI_API_KEYS", "key-one, key-two")
	t.Setenv("SHUTTUMANI_PORT", "9091")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.Server.Port != 9091 {
		t.Fatalf("expected port 9091, got %d", cfg.Server.Port)
	}
	if len(cfg.Auth.APIKeys) != 2 || cfg.Auth.APIKeys[0] != "key-one" || cfg.Auth.APIKeys[1] != "key-two" {
		t.Fatalf("unexpected api keys: %#v", cfg.Auth.APIKeys)
	}
	if cfg.Audio.OpusBitrate != 30000 {
		t.Fatalf("expected opus bitrate 30000, got %d", cfg.Audio.OpusBitrate)
	}
	if cfg.TTS.DefaultVoice != "ml-IN-SobhanaNeural" {
		t.Fatalf("unexpected default voice: %s", cfg.TTS.DefaultVoice)
	}
}

func TestLoadYAMLFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	content := `
server:
  port: 8888
auth:
  enabled: true
  api_keys: ["test-secret"]
audio:
  opus_bitrate: 24000
  opus_frame_duration_ms: 20
`
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load YAML failed: %v", err)
	}
	if cfg.Server.Port != 8888 {
		t.Fatalf("expected port 8888, got %d", cfg.Server.Port)
	}
	if cfg.Audio.OpusBitrate != 24000 {
		t.Fatalf("expected 24000, got %d", cfg.Audio.OpusBitrate)
	}
}

func TestValidateRejectsMissingAPIKey(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when auth enabled without api keys")
	}
}
