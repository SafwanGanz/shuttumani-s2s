package auth

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Authenticator struct {
	enabled         bool
	keys            [][]byte
	allowQueryKeyWS bool
	allowedOrigins  []string
	limiter         *RateLimiter
}

func NewAuthenticator(enabled bool, keys []string, allowQueryKeyWS bool, allowedOrigins []string, rpm, burst int) *Authenticator {
	byteKeys := make([][]byte, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k != "" {
			byteKeys = append(byteKeys, []byte(k))
		}
	}
	if rpm <= 0 {
		rpm = 120
	}
	if burst <= 0 {
		burst = 30
	}
	return &Authenticator{
		enabled:         enabled,
		keys:            byteKeys,
		allowQueryKeyWS: allowQueryKeyWS,
		allowedOrigins:  allowedOrigins,
		limiter:         NewRateLimiter(rpm, burst),
	}
}

func (a *Authenticator) Enabled() bool {
	return a.enabled
}

// ValidateKey checks candidate against configured keys in constant time.
func (a *Authenticator) ValidateKey(candidate string) bool {
	if !a.enabled {
		return true
	}
	cand := []byte(candidate)
	matched := 0
	for _, k := range a.keys {
		if subtle.ConstantTimeCompare(cand, k) == 1 {
			matched = 1
		}
	}
	return matched == 1
}

// ExtractKey reads the Bearer token from Authorization header.
// For WebSocket requests, optionally falls back to ?api_key= if enabled.
func (a *Authenticator) ExtractKey(r *http.Request, isWebSocket bool) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	if isWebSocket && a.allowQueryKeyWS {
		return strings.TrimSpace(r.URL.Query().Get("api_key"))
	}
	return ""
}

// CheckOrigin validates the request Origin header against allowedOrigins.
func (a *Authenticator) CheckOrigin(origin string) bool {
	if origin == "" {
		// Non-browser clients (curl, Python, Go, VoIP servers) typically omit Origin.
		return true
	}
	if len(a.allowedOrigins) == 0 {
		return true
	}
	for _, pattern := range a.allowedOrigins {
		pattern = strings.TrimSpace(pattern)
		if pattern == "*" {
			return true
		}
		if matchWildcard(strings.ToLower(pattern), strings.ToLower(origin)) {
			return true
		}
	}
	return false
}

func matchWildcard(pattern, value string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == value
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(value, parts[0]) {
		return false
	}
	rest := value[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(rest, parts[i])
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(parts[i]):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

func (a *Authenticator) AllowRequest(r *http.Request) bool {
	id := clientID(r)
	return a.limiter.Allow(id)
}

func clientID(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if first != "" {
			return first
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

// Middleware protects HTTP endpoints with API key auth, rate limiting, and origin checks.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !a.CheckOrigin(origin) {
				writeAuthError(w, http.StatusForbidden, "origin_not_allowed", "Request origin is not allowed.")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !a.AllowRequest(r) {
			writeAuthError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "Too many requests. Please slow down.")
			return
		}
		if a.enabled {
			key := a.ExtractKey(r, false)
			if key == "" || !a.ValidateKey(key) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="shuttumani-s2s"`)
				writeAuthError(w, http.StatusUnauthorized, "unauthorized", "Invalid or missing API key.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeAuthError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}

type bucket struct {
	tokens float64
	last   time.Time
}

// RateLimiter implements a simple thread-safe per-client token bucket.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64 // tokens per second
	burst   float64
	lastGC  time.Time
}

func NewRateLimiter(rpm, burst int) *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]*bucket),
		rate:    float64(rpm) / 60.0,
		burst:   float64(burst),
		lastGC:  time.Now(),
	}
}

func (rl *RateLimiter) Allow(key string) bool {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if now.Sub(rl.lastGC) > 5*time.Minute {
		for k, b := range rl.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(rl.buckets, k)
			}
		}
		rl.lastGC = now
	}

	b, ok := rl.buckets[key]
	if !ok {
		rl.buckets[key] = &bucket{
			tokens: rl.burst - 1,
			last:   now,
		}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	b.last = now
	b.tokens += elapsed * rl.rate
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
