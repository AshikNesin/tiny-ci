package srv

// The GitHub App: created through GitHub's manifest flow (GH-1, the same
// flow release-hub uses), installed on the account, its private key and
// webhook secret sealed at rest. The flow:
//
//  1. POST /api/v1/github/manifest returns GitHub's "new app" URL and a
//     manifest; the browser auto-submits it as a form. GitHub shows one
//     confirm screen and redirects to GET /api/v1/github/callback?code&state.
//     The code is converted (POST /app-manifests/{code}/conversions) into
//     the app's id, slug and private key.
//  2. POST /api/v1/github/install sends the browser to the app's install
//     page, where the user picks repositories; GitHub returns to
//     GET /api/v1/github/installed?installation_id&state.
//
// Each round trip to github.com is a flow: a random state (travels through
// GitHub) and a random binding (an httpOnly cookie on this browser only),
// both stored hashed, single use, 10 minutes.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	githubFlowCookie = "tci_github_flow"
	githubFlowPath   = "/api/v1/github"
	githubFlowTTL    = 10 * time.Minute
)

// githubBaseURL returns the control plane's public base URL when GitHub
// can use it: https, no credentials, query or fragment, not localhost.
// GitHub redirects the browser there and sends webhooks there.
func (s *Server) githubBaseURL() (string, error) {
	base := strings.TrimRight(s.baseURL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || isLocalhost(u.Host) {
		return "", fmt.Errorf("start tiny-ci with -base-url (or TINY_CI_BASE_URL) set to its public https URL before connecting GitHub; it is %q", s.baseURL)
	}
	return base, nil
}

func isLocalhost(host string) bool {
	h := host
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

// canStoreGithubKey: sealing needs TINY_CI_SECRET_KEY (or the dev opt-in).
func (s *Server) canStoreGithubKey() bool {
	if os.Getenv("ALLOW_PLAINTEXT_CREDS") == "1" {
		return true
	}
	k, err := loadSecretKey()
	return err == nil && k != nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- flows ----

func (s *Server) beginGithubFlow(ctx context.Context, w http.ResponseWriter, kind string) (string, error) {
	q := dbgen.New(s.DB)
	now := time.Now()
	_ = q.DeleteExpiredGithubFlows(ctx, now)
	state, binding := randomHex(24), randomHex(24)
	if err := q.CreateGithubFlow(ctx, dbgen.CreateGithubFlowParams{
		State: hashToken(state), Binding: hashToken(binding), Kind: kind, ExpiresAt: now.Add(githubFlowTTL),
	}); err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name: githubFlowCookie, Value: binding, Path: githubFlowPath,
		HttpOnly: true, Secure: strings.HasPrefix(s.baseURL, "https://"),
		SameSite: http.SameSiteLaxMode, MaxAge: int(githubFlowTTL.Seconds()),
	})
	return state, nil
}

// claimGithubFlow consumes a flow: state from GitHub's redirect, binding
// from this browser's cookie. Each flow can be claimed once.
func (s *Server) claimGithubFlow(ctx context.Context, r *http.Request, kind string) error {
	state := r.URL.Query().Get("state")
	c, err := r.Cookie(githubFlowCookie)
	if err != nil || c.Value == "" || len(state) < 32 || len(state) > 100 {
		return errors.New("missing or invalid GitHub setup state")
	}
	n, err := dbgen.New(s.DB).ClaimGithubFlow(ctx, dbgen.ClaimGithubFlowParams{
		State: hashToken(state), Binding: hashToken(c.Value), Kind: kind, ExpiresAt: time.Now(),
	})
	if err != nil || n != 1 {
		return errors.New("GitHub setup expired or is invalid. Start again from Settings → GitHub")
	}
	return nil
}

// ---- registration (manifest flow) ----

// handleV1GithubManifest POST /api/v1/github/manifest {organization?}
// → {url, manifest}: the browser form-posts the manifest to GitHub.
func (s *Server) handleV1GithubManifest(w http.ResponseWriter, r *http.Request) {
	base, err := s.githubBaseURL()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.canStoreGithubKey() {
		writeErr(w, http.StatusBadRequest, "set TINY_CI_SECRET_KEY (32-byte base64/hex) before registering a GitHub App: its private key is stored sealed")
		return
	}
	if _, err := dbgen.New(s.DB).GetGithubApp(r.Context()); err == nil {
		writeErr(w, http.StatusConflict, "disconnect the existing GitHub App before registering another")
		return
	}
	state, err := s.beginGithubFlow(r.Context(), w, "manifest")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	target := s.githubWeb + "/settings/apps/new"
	if org := strings.TrimSpace(r.FormValue("organization")); org != "" {
		target = s.githubWeb + "/organizations/" + url.PathEscape(org) + "/settings/apps/new"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url": target + "?state=" + state,
		"manifest": map[string]any{
			// GitHub App names are global; a random suffix keeps every
			// tiny-ci's app distinct.
			"name":         "tiny-ci " + randomHex(4),
			"url":          base,
			"description":  "Self-hosted GitHub Actions runners for " + base + ": one fresh VM per job, destroyed afterwards.",
			"redirect_url": base + githubFlowPath + "/callback",
			"setup_url":    base + githubFlowPath + "/installed",
			"public":       false,
			"hook_attributes": map[string]any{
				"url":    base + "/webhook",
				"active": true,
			},
			// Exactly the permissions from PRD §10 — nothing on contents,
			// pull requests, issues, secrets or workflows.
			"default_permissions": appPermissions,
			// Only events GitHub Apps can subscribe to. installation and
			// installation_repositories MUST NOT be listed: GitHub rejects
			// the manifest ("Default events unsupported") because every
			// app receives them automatically without subscribing
			// (https://docs.github.com/en/webhooks/webhook-events-and-payloads).
			// The webhook handler still processes them.
			"default_events": manifestEvents(),
		},
	})
}

// manifestEvents returns the subscribe-able events tiny-ci needs:
// workflow_job is the job queue (Actions read), repository covers
// visibility changes (Metadata read). installation,
// installation_repositories and friends are delivered to all apps by
// default and cannot be subscribed to.
func manifestEvents() []string {
	return []string{"workflow_job", "repository"}
}

// githubCallback wraps the two browser redirects back from github.com: no
// envelope, always a redirect to Settings → GitHub with the outcome.
func (s *Server) githubCallback(kind string, complete func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.SetCookie(w, &http.Cookie{Name: githubFlowCookie, Value: "", Path: githubFlowPath, MaxAge: -1})
		outcome := kind
		if !s.validSession(r) {
			outcome = "error"
		} else if err := s.claimGithubFlow(r.Context(), r, kind); err != nil {
			slog.Warn("github setup rejected", "step", kind, "err", err.Error())
			outcome = "error"
		} else if err := complete(r); err != nil {
			slog.Warn("github setup failed", "step", kind, "err", err.Error())
			outcome = "error"
		}
		http.Redirect(w, r, "/settings/github?github="+outcome, http.StatusSeeOther)
	}
}

// completeGithubManifest converts the manifest code into the app's
// credentials and stores them (private key and webhook secret sealed).
func (s *Server) completeGithubManifest(r *http.Request) error {
	ctx := r.Context()
	code := r.URL.Query().Get("code")
	if code == "" || len(code) > 200 {
		return errors.New("missing manifest code")
	}
	q := dbgen.New(s.DB)
	if _, err := q.GetGithubApp(ctx); err == nil {
		return errors.New("a GitHub App is already connected")
	}
	var conv struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		ClientID      string `json:"client_id"`
		ClientSecret  string `json:"client_secret"`
		PEM           string `json:"pem"`
		WebhookSecret string `json:"webhook_secret"`
	}
	if err := s.githubJSON(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &conv); err != nil {
		return err
	}
	if conv.ID <= 0 || conv.Slug == "" || conv.PEM == "" {
		return errors.New("GitHub returned incomplete app credentials")
	}
	if _, err := parseAppKey([]byte(conv.PEM)); err != nil {
		return err
	}
	sealedKey, err := encryptSecret([]byte(conv.PEM))
	if err != nil {
		return fmt.Errorf("store the GitHub App key: %w", err)
	}
	sealedWebhook, err := encryptSecret([]byte(conv.WebhookSecret))
	if err != nil {
		return fmt.Errorf("store the webhook secret: %w", err)
	}
	n, err := q.InsertGithubApp(ctx, dbgen.InsertGithubAppParams{
		AppID: conv.ID, Slug: conv.Slug, ClientID: conv.ClientID,
		ClientSecret: "", PrivateKey: sealedKey, WebhookSecret: sealedWebhook,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("a GitHub App is already connected")
	}
	s.githubTokens.clear()
	s.audit(ctx, "admin", "github.connect", fmt.Sprintf("app %s (%d)", conv.Slug, conv.ID))
	return nil
}

// handleV1GithubInstall POST /api/v1/github/install → {url}
func (s *Server) handleV1GithubInstall(w http.ResponseWriter, r *http.Request) {
	app, err := dbgen.New(s.DB).GetGithubApp(r.Context())
	if err != nil {
		writeErr(w, http.StatusConflict, errNoGithubApp.Error())
		return
	}
	state, err := s.beginGithubFlow(r.Context(), w, "install")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"url": s.githubWeb + "/apps/" + url.PathEscape(app.Slug) + "/installations/new?state=" + state,
	})
}

// completeGithubInstall: the installation_id in the redirect is not
// authority; the app's installation list is.
func (s *Server) completeGithubInstall(r *http.Request) error {
	id, err := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if err != nil || id <= 0 {
		// setup_action=request: an org admin still has to approve it.
		if r.URL.Query().Get("setup_action") == "request" {
			return nil
		}
		return errors.New("missing installation id")
	}
	installations, err := s.listInstallations(r.Context())
	if err != nil {
		return err
	}
	for _, inst := range installations {
		if inst.ID == id {
			s.audit(r.Context(), "admin", "github.install", fmt.Sprintf("installation %d", id))
			s.scheduler.syncGithub() // the browser lands on Settings: show the repos now
			return nil
		}
	}
	return errors.New("installation not found for this app")
}

// handleV1GithubDisconnect POST /api/v1/github/disconnect: forgets the app
// locally. It stays registered and installed on GitHub.
func (s *Server) handleV1GithubDisconnect(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	if _, err := q.GetGithubApp(r.Context()); err == nil {
		if err := q.DeleteGithubApp(r.Context()); err != nil {
			writeErr(w, http.StatusInternalServerError, "db error")
			return
		}
	}
	_ = q.DeleteGithubFlows(r.Context())
	s.githubTokens.clear()
	s.audit(r.Context(), "admin", "github.disconnect", "")
	writeJSON(w, http.StatusOK, map[string]bool{"disconnected": true})
}
