package srv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// authClient drives the full handler (security headers included) with one
// browser's cookie.
type authClient struct {
	t      *testing.T
	h      http.Handler
	cookie string
}

func (c *authClient) do(method, path string, body any, hdr map[string]string) *httptest.ResponseRecorder {
	c.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if sc := rec.Header().Get("Set-Cookie"); strings.HasPrefix(sc, sessionCookie+"=") {
		c.cookie = strings.SplitN(sc, ";", 2)[0]
	}
	return rec
}

func newAuthEnv(t *testing.T) (*testEnv, *authClient) {
	env := newTestEnv(t)
	c := &authClient{t: t, h: env.handler()}
	if rec := c.do("POST", "/api/v1/auth/setup", map[string]string{"password": "long-password"}, nil); rec.Code != 200 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	return env, c
}

// Session routes refuse cross-site writes, not just the sign-in routes.
func TestSessionRoutesRefuseCrossSite(t *testing.T) {
	_, c := newAuthEnv(t)
	rec := c.do("POST", "/api/v1/profiles", map[string]any{"name": "evil"}, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST with a valid session: %d %s", rec.Code, rec.Body)
	}
	rec = c.do("POST", "/api/v1/profiles", map[string]any{"name": "evil"}, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign Origin: %d", rec.Code)
	}
}

func TestLoginThrottle(t *testing.T) {
	_, c := newAuthEnv(t)
	for i := 0; i < 5; i++ {
		if rec := c.do("POST", "/api/v1/auth/login", map[string]string{"password": "nope"}, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d", i, rec.Code)
		}
	}
	rec := c.do("POST", "/api/v1/auth/login", map[string]string{"password": "long-password"}, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("after 5 failures even the right password waits: %d %s", rec.Code, rec.Body)
	}
}

// A password change signs out every other session.
func TestPasswordChangeRevokesSessions(t *testing.T) {
	env, a := newAuthEnv(t)
	b := &authClient{t: t, h: env.handler()}
	if rec := b.do("POST", "/api/v1/auth/login", map[string]string{"password": "long-password"}, nil); rec.Code != 200 {
		t.Fatalf("login: %d", rec.Code)
	}
	if rec := a.do("POST", "/api/v1/settings/password", map[string]string{"current": "long-password", "next": "another-password"}, nil); rec.Code != 200 {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	if rec := b.do("GET", "/api/v1/auth/me", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the other session survived the password change: %d", rec.Code)
	}
	if rec := a.do("GET", "/api/v1/auth/me", nil, nil); rec.Code != 200 {
		t.Fatalf("the changing browser was signed out: %d", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	_, c := newAuthEnv(t)
	rec := c.do("GET", "/", nil, nil)
	for _, h := range []string{"X-Frame-Options", "X-Content-Type-Options", "Content-Security-Policy", "Referrer-Policy"} {
		if rec.Header().Get(h) == "" {
			t.Errorf("missing %s", h)
		}
	}
}

// First-run setup is claimed once: of several racing requests exactly one
// sets the password, and it is the one that was told it won.
func TestSetupRaceHasOneWinner(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	const n = 8
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := &authClient{t: t, h: h}
			codes[i] = c.do("POST", "/api/v1/auth/setup", map[string]string{"password": fmt.Sprintf("password-%d", i)}, nil).Code
		}()
	}
	wg.Wait()
	winner := -1
	for i, code := range codes {
		if code == 200 {
			if winner >= 0 {
				t.Fatalf("two setups won: %d and %d (%v)", winner, i, codes)
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("no setup won: %v", codes)
	}
	if !env.validPassword(fmt.Sprintf("password-%d", winner)) {
		t.Fatal("the stored password is not the winner's")
	}
}
