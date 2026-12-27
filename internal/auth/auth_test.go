package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateKeyConstantTime(t *testing.T) {
	a := NewAuthenticator(true, []string{"secret-1", "secret-2"}, false, nil, 60, 10)
	if !a.ValidateKey("secret-1") {
		t.Fatal("expected secret-1 to be valid")
	}
	if !a.ValidateKey("secret-2") {
		t.Fatal("expected secret-2 to be valid")
	}
	if a.ValidateKey("secret-3") {
		t.Fatal("expected secret-3 to be invalid")
	}
	if a.ValidateKey("") {
		t.Fatal("expected empty key to be invalid")
	}
}

func TestCheckOrigin(t *testing.T) {
	a := NewAuthenticator(true, []string{"k"}, false, []string{"http://localhost:*", "https://voice.example.com"}, 60, 10)
	if !a.CheckOrigin("") {
		t.Fatal("empty origin should be allowed")
	}
	if !a.CheckOrigin("http://localhost:3000") {
		t.Fatal("localhost:3000 should be allowed")
	}
	if !a.CheckOrigin("https://voice.example.com") {
		t.Fatal("voice.example.com should be allowed")
	}
	if a.CheckOrigin("https://evil.example.org") {
		t.Fatal("evil origin should be rejected")
	}
}

func TestMiddlewareAuthAndRateLimit(t *testing.T) {
	a := NewAuthenticator(true, []string{"mykey"}, false, []string{"http://localhost:*"}, 60, 2)
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Missing key -> 401
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "1.2.3.4:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Valid key -> 200
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "1.2.3.4:1234"
	req.Header.Set("Authorization", "Bearer mykey")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// Burst exhausted (burst=2) -> 429
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "1.2.3.4:1234"
	req.Header.Set("Authorization", "Bearer mykey")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
}
