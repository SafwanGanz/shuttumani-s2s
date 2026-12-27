package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shuttumani/shuttumani-s2s/internal/auth"
	"github.com/shuttumani/shuttumani-s2s/internal/config"
	"github.com/shuttumani/shuttumani-s2s/internal/monitoring"
)

func TestHealthAndAuthRoutes(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.APIKeys = []string{"test-key"}
	authenticator := auth.NewAuthenticator(true, cfg.Auth.APIKeys, false, nil, 120, 30)
	srv := NewServer(cfg, authenticator, nil, nil, nil, monitoring.NewMetrics(), nil, nil)
	h := srv.Routes()

	// /health should be accessible without auth
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /health 200, got %d", rec.Code)
	}

	// /v1/voices requires auth
	req = httptest.NewRequest(http.MethodGet, "/v1/voices", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected /v1/voices 401 without key, got %d", rec.Code)
	}

	// /v1/voices with valid Bearer token returns ml-IN-SobhanaNeural
	req = httptest.NewRequest(http.MethodGet, "/v1/voices", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /v1/voices 200, got %d", rec.Code)
	}
	var body struct {
		DefaultVoice string `json:"default_voice"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal voices: %v", err)
	}
	if body.DefaultVoice != "ml-IN-SobhanaNeural" {
		t.Fatalf("unexpected default voice: %q", body.DefaultVoice)
	}
}
