package srv

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The SPA answers client routes with index.html, serves hashed assets
// with a long cache, 404s a missing chunk, and carries tiny-ci's CSP (not
// one of its own).
func TestSPAServesUIWithTinyCICSP(t *testing.T) {
	s, err := New(Options{
		DBPath:  t.TempDir() + "/test.sqlite3",
		BaseURL: "http://127.0.0.1:1",
		UI: fstest.MapFS{
			"index.html":      {Data: []byte("<!doctype html><title>tiny-ci</title>")},
			"assets/app-1.js": {Data: []byte("console.log(1)")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	h := s.handler()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}

	rec := get("/jobs/42")
	if rec.Code != http.StatusOK || rec.Body.String() != "<!doctype html><title>tiny-ci</title>" {
		t.Fatalf("client route: %d %q", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'; object-src 'none'; base-uri 'self'" {
		t.Errorf("CSP = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("index Cache-Control = %q", got)
	}

	rec = get("/assets/app-1.js")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get("/assets/old-0.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing chunk: %d, want 404", rec.Code)
	}
}

// A binary built without the UI says so, and points at make build.
func TestSPANotBuiltPage(t *testing.T) {
	rec := httptest.NewRecorder()
	spaHandler(fstest.MapFS{}).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "The API and webhook endpoints work regardless.") {
		t.Fatalf("not-built page: %d %q", rec.Code, rec.Body)
	}
}
