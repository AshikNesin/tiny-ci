package srv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// newGithubClientServer is a Server (no scheduler loops) talking to h.
func newGithubClientServer(t *testing.T, h http.Handler) *Server {
	t.Helper()
	t.Setenv("ALLOW_PLAINTEXT_CREDS", "1")
	gh := httptest.NewServer(h)
	t.Cleanup(gh.Close)
	s, err := New(Options{DBPath: t.TempDir() + "/c.sqlite3", BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	s.githubAPI = gh.URL
	seedTestApp(t, s)
	return s
}

// A cached installation token that GitHub no longer accepts is replaced
// once and the call succeeds; the app JWT is signed once and reused.
func TestInstallationCallRefreshesOn401(t *testing.T) {
	var mu sync.Mutex
	mints, jwts := 0, map[string]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/7/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		mints++
		jwts[r.Header.Get("Authorization")] = true
		n := mints
		mu.Unlock()
		writeTestJSON(w, map[string]any{"token": fmt.Sprintf("tok-%d", n), "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /repos/acme/w/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer revoked" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		writeTestJSON(w, map[string]any{"event": "push", "head_branch": "main", "head_repository": map[string]string{"full_name": "acme/w"}})
	})
	s := newGithubClientServer(t, mux)
	ctx := context.Background()

	s.githubTokens.put("inst:7", "revoked", time.Now().Add(time.Hour))
	rc, err := s.getRunContext(ctx, 7, "acme", "w", 1)
	if err != nil || rc.Event != "push" {
		t.Fatalf("expected the retry to succeed: %+v %v", rc, err)
	}
	if mints != 1 {
		t.Fatalf("one fresh token should be minted, got %d", mints)
	}
	// Force two more mints: the same signed JWT is reused.
	for i := 0; i < 2; i++ {
		if _, err := s.installationToken(ctx, 7, true); err != nil {
			t.Fatal(err)
		}
	}
	if len(jwts) != 1 {
		t.Fatalf("the app JWT should be signed once and reused, saw %d", len(jwts))
	}
}

// An app with more than 100 installations keeps all of them.
func TestListInstallationsPaginates(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := 100
		if page == 2 {
			n = 30
		} else if page > 2 {
			n = 0
		}
		out := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, map[string]any{"id": page*1000 + i})
		}
		writeTestJSON(w, out)
	})
	s := newGithubClientServer(t, mux)
	got, err := s.listInstallations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 130 {
		t.Fatalf("want 130 installations, got %d", len(got))
	}
}
