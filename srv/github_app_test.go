package srv

// The manifest GitHub validates when registering tiny-ci's App. GitHub
// rejects a manifest that lists events no app may subscribe to
// ("Default events unsupported: installation and
// installation_repositories"): every app receives those automatically
// (docs.github.com — Webhook events and payloads: "All GitHub Apps
// receive this event by default. You cannot manually subscribe to this
// event."). This pins the manifest so a regression cannot ship, and the
// signed-webhook dispatch of the automatic events so GH-2 stays whole.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// events that are delivered to every GitHub App and must never appear in
// a manifest's default_events.
var automaticAppEvents = map[string]bool{
	"installation":              true,
	"installation_repositories": true,
	"installation_target":       true,
	"github_app_authorization":  true,
}

func TestManifestDefaultEvents(t *testing.T) {
	env := newTestEnv(t)
	env.baseURL = "https://tiny-ci.example.com"

	// The handler refuses to register a second app while one is connected;
	// this test starts from a clean slate.
	if err := dbgen.New(env.DB).DeleteGithubApp(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Sign in (first run: set the admin password).
	setupBody, _ := json.Marshal(map[string]string{"password": "long-password"})
	req := httptest.NewRequest("POST", "/api/v1/auth/setup", bytes.NewReader(setupBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := rec.Header().Get("Set-Cookie")

	req = httptest.NewRequest("POST", "/api/v1/github/manifest", nil)
	req.Header.Set("Cookie", cookie)
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("manifest: %d %s", rec.Code, rec.Body.String())
	}

	var out struct {
		Success bool `json:"success"`
		Data    struct {
			URL      string         `json:"url"`
			Manifest map[string]any `json:"manifest"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Success {
		t.Fatalf("manifest response: %s", rec.Body.String())
	}

	// The events tiny-ci subscribes to — and nothing GitHub would reject.
	events, _ := out.Data.Manifest["default_events"].([]any)
	got := make([]string, 0, len(events))
	for _, e := range events {
		name, _ := e.(string)
		got = append(got, name)
		if automaticAppEvents[name] {
			t.Errorf("manifest subscribes to %q, which GitHub rejects (automatic event)", name)
		}
	}
	want := []string{"workflow_job", "repository"}
	if len(got) != len(want) {
		t.Fatalf("default_events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("default_events = %v, want %v", got, want)
		}
	}

	// Permissions stay exactly the PRD §10 set.
	perms, _ := out.Data.Manifest["default_permissions"].(map[string]any)
	if len(perms) != 3 || perms["metadata"] != "read" || perms["actions"] != "read" || perms["administration"] != "write" {
		t.Fatalf("default_permissions = %v", perms)
	}

	// The webhook URL GitHub will deliver to, and the browser's target.
	hook, _ := out.Data.Manifest["hook_attributes"].(map[string]any)
	if hook["url"] != "https://tiny-ci.example.com/webhook" {
		t.Fatalf("hook url: %v", hook["url"])
	}
	if !bytes.Contains([]byte(out.Data.URL), []byte("/settings/apps/new")) {
		t.Fatalf("registration url: %q", out.Data.URL)
	}
}

// The automatic events keep arriving (subscribed or not), and the intake
// still processes them: an installation event registers the installation
// (GH-2).
func TestWebhookHandlesAutomaticEvents(t *testing.T) {
	env := newTestEnv(t)
	payload, _ := json.Marshal(map[string]any{
		"action":       "created",
		"installation": map[string]any{"id": 777},
	})
	mac := hmac.New(sha256.New, []byte(env.webhookSecret))
	mac.Write(payload)
	req := httptest.NewRequest("POST", "/webhook", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "installation")
	req.Header.Set("X-GitHub-Delivery", "auto-1")
	req.Header.Set("X-Hub-Signature-256", "sha256="+fmt.Sprintf("%x", mac.Sum(nil)))
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("installation event: %d %s", rec.Code, rec.Body.String())
	}
	rows, err := dbgen.New(env.DB).ListInstallations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.ID == 777 {
			found = true
		}
	}
	if !found {
		t.Fatalf("installation 777 not recorded: %v", rows)
	}
}

func TestDeliveriesToRetry(t *testing.T) {
	list := []appDelivery{ // newest first
		{ID: 9, GUID: "a", StatusCode: 200}, // a: redelivered OK
		{ID: 8, GUID: "a", StatusCode: 500},
		{ID: 7, GUID: "b", StatusCode: 502}, // b: retry the newest attempt
		{ID: 6, GUID: "b", StatusCode: 500},
		{ID: 5, GUID: "c", StatusCode: 500}, // c: failed 3 times, leave it
		{ID: 4, GUID: "c", StatusCode: 500},
		{ID: 3, GUID: "c", StatusCode: 500},
		{ID: 2, GUID: "d", StatusCode: 500}, // d: tiny-ci processed it
	}
	got := deliveriesToRetry(list, func(g string) bool { return g == "d" })
	if len(got) != 1 || got[0] != 7 {
		t.Fatalf("got %v, want [7]", got)
	}
}
