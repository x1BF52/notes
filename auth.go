package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

const (
	ownerCookieName = "notes_auth"
	ownerCookieTTL  = 5 * 24 * 3600 // aligns with PocketBase default 5-day auth token
	minTokenLength  = 24
)

type Config struct {
	SiteTitle       string
	SiteSubtitle    string
	AgentHashes     [][32]byte
	SecureCookie    string // "auto" | "true" | "false"
	CSRFSecret      []byte
	NodeImageAPIKey string
	MaxBodyBytes    int64
}

func isPlaceholderSecret(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	for _, pat := range []string{"replace_with", "changeme", "change_me", "your_token", "example_token", "placeholder"} {
		if strings.Contains(low, pat) {
			return true
		}
	}
	return false
}

func loadConfig() (*Config, error) {
	cfg := &Config{
		SiteTitle:    envOr("NOTES_SITE_TITLE", "Notes"),
		SiteSubtitle: envOr("NOTES_SITE_SUBTITLE", "个人技术备忘录与博客"),
		SecureCookie: strings.ToLower(strings.TrimSpace(envOr("NOTES_SECURE_COOKIE", "auto"))),
		MaxBodyBytes: 1 << 20, // 1 MiB
	}

	switch cfg.SecureCookie {
	case "auto", "true", "false":
	default:
		return nil, fmt.Errorf("invalid NOTES_SECURE_COOKIE=%q (must be auto, true, or false)", cfg.SecureCookie)
	}

	if raw := strings.TrimSpace(os.Getenv("NOTES_AGENT_TOKENS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			if len(tok) < minTokenLength {
				return nil, fmt.Errorf("NOTES_AGENT_TOKENS entry too short (minimum %d chars)", minTokenLength)
			}
			if isPlaceholderSecret(tok) {
				return nil, fmt.Errorf("NOTES_AGENT_TOKENS contains placeholder value; generate a real random token")
			}
			cfg.AgentHashes = append(cfg.AgentHashes, sha256.Sum256([]byte(tok)))
		}
	}

	if secret := strings.TrimSpace(os.Getenv("NOTES_CSRF_SECRET")); secret != "" {
		if len(secret) < minTokenLength {
			return nil, fmt.Errorf("NOTES_CSRF_SECRET too short (minimum %d chars)", minTokenLength)
		}
		if isPlaceholderSecret(secret) {
			return nil, fmt.Errorf("NOTES_CSRF_SECRET contains placeholder value; generate a real random secret")
		}
		h := sha256.Sum256([]byte(secret))
		cfg.CSRFSecret = h[:]
	} else {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("generate csrf secret: %w", err)
		}
		cfg.CSRFSecret = buf
	}

	if niKey := strings.TrimSpace(os.Getenv("NOTES_NODEIMAGE_API_KEY")); niKey != "" {
		if len(niKey) < minTokenLength || isPlaceholderSecret(niKey) {
			return nil, fmt.Errorf("NOTES_NODEIMAGE_API_KEY is invalid or placeholder")
		}
		if strings.ContainsAny(niKey, "\r\n") {
			return nil, fmt.Errorf("NOTES_NODEIMAGE_API_KEY contains invalid newline characters")
		}
		cfg.NodeImageAPIKey = niKey
	}

	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func (c *Config) verifyAgentToken(r *http.Request) bool {
	if len(c.AgentHashes) == 0 {
		return false
	}
	token := strings.TrimSpace(r.Header.Get("X-Agent-Token"))
	if token == "" {
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if len(token) < minTokenLength {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	matched := 0
	for i := range c.AgentHashes {
		matched |= subtle.ConstantTimeCompare(sum[:], c.AgentHashes[i][:])
	}
	return matched == 1
}

func (c *Config) isSecureRequest(r *http.Request) bool {
	switch c.SecureCookie {
	case "true":
		return true
	case "false":
		return false
	default:
		if r.TLS != nil {
			return true
		}
		return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	}
}

func isOwnerRecord(rec *core.Record) bool {
	return rec != nil && rec.Collection().Name == usersCollectionName && rec.GetBool("is_owner")
}

func (c *Config) currentOwner(e *core.RequestEvent) (*core.Record, string) {
	ck, err := e.Request.Cookie(ownerCookieName)
	if err != nil || strings.TrimSpace(ck.Value) == "" {
		return nil, ""
	}
	rec, err := e.App.FindAuthRecordByToken(ck.Value, core.TokenTypeAuth)
	if err != nil || !isOwnerRecord(rec) {
		return nil, ""
	}
	return rec, ck.Value
}

func (c *Config) setOwnerCookie(e *core.RequestEvent, token string) {
	http.SetCookie(e.Response, &http.Cookie{
		Name:     ownerCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   ownerCookieTTL,
		HttpOnly: true,
		Secure:   c.isSecureRequest(e.Request),
		SameSite: http.SameSiteLaxMode,
	})
}

func (c *Config) clearOwnerCookie(e *core.RequestEvent) {
	http.SetCookie(e.Response, &http.Cookie{
		Name:     ownerCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   c.isSecureRequest(e.Request),
		SameSite: http.SameSiteLaxMode,
	})
}

func (c *Config) csrfToken(cookieVal string) string {
	mac := hmac.New(sha256.New, c.CSRFSecret)
	mac.Write([]byte("notes-csrf-v1:"))
	mac.Write([]byte(cookieVal))
	return hex.EncodeToString(mac.Sum(nil))
}

func (c *Config) verifyCSRFHeader(r *http.Request, cookieVal string) bool {
	if !verifySameOrigin(r) {
		return false
	}
	got := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if got == "" {
		return false
	}
	expected := c.csrfToken(cookieVal)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func (c *Config) verifyCSRFForm(r *http.Request, cookieVal string) bool {
	if !verifySameOrigin(r) {
		return false
	}
	got := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if got == "" {
		got = strings.TrimSpace(r.PostForm.Get("_csrf"))
	}
	if got == "" {
		return false
	}
	expected := c.csrfToken(cookieVal)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func verifySameOrigin(r *http.Request) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

func setSecurityHeaders(w http.ResponseWriter, private bool) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; img-src 'self' https: data:; style-src 'self'; script-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
	if private {
		h.Set("Cache-Control", "private, no-store")
	}
}

// loginLimiter is a bounded in-memory sliding-window rate limiter for /login.
type loginLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	maxHits int
	hits    map[string][]time.Time
}

func newLoginLimiter(maxHits int, window time.Duration) *loginLimiter {
	return &loginLimiter{
		window:  window,
		maxHits: maxHits,
		hits:    make(map[string][]time.Time),
	}
}

func (l *loginLimiter) allow(key string) bool {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.hits) >= 512 {
		for k, times := range l.hits {
			if len(times) == 0 || times[len(times)-1].Before(cutoff) {
				delete(l.hits, k)
			}
		}
		if _, exists := l.hits[key]; !exists && len(l.hits) >= 512 {
			var oldestKey string
			var oldestTime time.Time
			for k, times := range l.hits {
				last := time.Time{}
				if len(times) > 0 {
					last = times[len(times)-1]
				}
				if oldestKey == "" || last.Before(oldestTime) {
					oldestKey = k
					oldestTime = last
				}
			}
			if oldestKey != "" {
				delete(l.hits, oldestKey)
			}
		}
	}

	prev := l.hits[key]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= l.maxHits {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}
