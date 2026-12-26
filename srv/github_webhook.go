package srv

// Webhook intake (GH-2): signature verification, delivery dedupe, event
// parsing and dispatch to the scheduler. Every delivery is processed
// exactly once; GitHub is the only thing that can talk to this endpoint
// (HMAC with the app's webhook secret, PRD §7).

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// workflowJobEvent is the `workflow_job` webhook payload (the fields
// tiny-ci uses).
type workflowJobEvent struct {
	Action      string `json:"action"`
	WorkflowJob struct {
		ID         int64    `json:"id"`
		RunID      int64    `json:"run_id"`
		RunAttempt int64    `json:"run_attempt"`
		Name       string   `json:"name"`
		HTMLURL    string   `json:"html_url"`
		HeadBranch string   `json:"head_branch"`
		HeadSHA    string   `json:"head_sha"`
		Status     string   `json:"status"`
		Conclusion string   `json:"conclusion"`
		Labels     []string `json:"labels"`
		RunnerName string   `json:"runner_name"`
		RunnerID   int64    `json:"runner_id"`
	} `json:"workflow_job"`
	Repository   repoPayload     `json:"repository"`
	Organization json.RawMessage `json:"organization"`
	Installation *installation   `json:"installation"`
}

type owner struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type installation struct {
	ID int64 `json:"id"`
}

// handleWebhook is POST /webhook.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}

	secret, err := s.webhookSecret(r.Context())
	if err != nil {
		// No app connected yet: nothing can legitimately arrive.
		http.Error(w, "no GitHub App connected", http.StatusServiceUnavailable)
		return
	}
	if !verifyWebhookSignature(body, r.Header.Get("X-Hub-Signature-256"), secret) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}

	// Dedupe by delivery id (PRD §7: replays dropped).
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery != "" {
		n, err := dbgen.New(s.DB).InsertDelivery(r.Context(), delivery)
		if err == nil && n == 0 {
			w.WriteHeader(http.StatusAccepted) // duplicate delivery: drop
			return
		}
	}

	event := r.Header.Get("X-GitHub-Event")
	switch event {
	case "workflow_job":
		if err := s.handleWorkflowJob(w, r, body); err != nil {
			// Not recorded after all: GitHub's retry or redelivery (GH-4)
			// must be processed, not dropped as a replay.
			if delivery != "" {
				_ = dbgen.New(s.DB).DeleteDelivery(context.Background(), delivery)
			}
			slog.Error("webhook: workflow_job not processed", "delivery", delivery, "error", err)
			http.Error(w, "not processed; retry", http.StatusInternalServerError)
		}
	case "installation", "installation_repositories":
		s.handleInstallationEvent(w, r, body, event)
	case "repository":
		s.handleRepositoryEvent(w, r, body)
	case "ping":
		slog.Info("webhook: ping from GitHub")
		w.WriteHeader(http.StatusOK)
	default:
		// Unknown events are acked so GitHub does not retry them.
		w.WriteHeader(http.StatusOK)
	}
}

// webhookSecret returns the app's webhook secret (sealed in the DB,
// unsealed for the HMAC check).
func (s *Server) webhookSecret(ctx context.Context) (string, error) {
	app, err := dbgen.New(s.DB).GetGithubApp(ctx)
	if err != nil {
		return "", errNoGithubApp
	}
	if app.WebhookSecret == "" {
		return "", errNoGithubApp
	}
	raw, err := decryptSecret(app.WebhookSecret)
	if err != nil {
		return "", fmt.Errorf("webhook secret: %w", err)
	}
	return string(raw), nil
}

// verifyWebhookSignature checks sha256=<hex> HMAC (constant time).
func verifyWebhookSignature(body []byte, header, secret string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	given, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(given, mac.Sum(nil))
}

func (s *Server) providerJob(ctx context.Context, labels []string) bool {
	rows, err := dbgen.New(s.DB).ListProviders(ctx)
	if err != nil {
		return false
	}
	return providerByLabel(rows, labels) != nil
}

// handleWorkflowJob: queued → scheduler.jobQueued; in_progress →
// jobInProgress; completed → jobCompleted (PRD §4). An error means nothing
// was written: the caller answers 500 so GitHub delivers it again.
func (s *Server) handleWorkflowJob(w http.ResponseWriter, r *http.Request, body []byte) error {
	var ev workflowJobEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return nil
	}
	if _, ours := profileFromLabels(ev.WorkflowJob.Labels); !ours {
		if !s.providerJob(r.Context(), ev.WorkflowJob.Labels) {
			w.WriteHeader(http.StatusOK) // not a tiny-ci job: ignore
			return nil
		}
	}
	switch ev.Action {
	case "queued":
		if err := s.scheduler.jobQueued(r.Context(), ev); err != nil {
			return err
		}
	case "in_progress":
		s.scheduler.jobInProgress(ev.WorkflowJob.ID, ev.WorkflowJob.RunnerName, ev.WorkflowJob.RunnerID)
	case "completed":
		s.scheduler.jobCompleted(ev.WorkflowJob.ID, ev.WorkflowJob.Conclusion)
	default:
		// waiting / requested states on hosted runners: not ours.
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// handleInstallationEvent keeps installations and their repositories in
// sync (GH-2).
func (s *Server) handleInstallationEvent(w http.ResponseWriter, r *http.Request, body []byte, event string) {
	ctx := r.Context()
	q := dbgen.New(s.DB)
	if event == "installation" {
		var ev struct {
			Action       string       `json:"action"`
			Installation installation `json:"installation"`
		}
		if err := json.Unmarshal(body, &ev); err != nil {
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		switch ev.Action {
		case "created", "new_permissions_accepted":
			_, _ = q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{
				ID: ev.Installation.ID, AccountLogin: "", AccountType: "User",
			})
			s.scheduler.requestSync()
		case "deleted":
			_ = q.MarkInstallationRemoved(ctx, dbgen.MarkInstallationRemovedParams{
				RemovedAt: timePtrNow(), ID: ev.Installation.ID,
			})
			s.scheduler.wakeNow()
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	var ev struct {
		Action        string        `json:"action"`
		Installation  installation  `json:"installation"`
		Repositories  []repoPayload `json:"repositories_added"`
		Removed       []repoPayload `json:"repositories_removed"`
		RepositorySel []repoPayload `json:"repositories_selected"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	var repos []repoPayload
	switch ev.Action {
	case "added":
		repos = ev.Repositories
	case "removed":
		repos = ev.Removed
		for _, rp := range repos {
			_ = q.DeleteRepo(ctx, rp.ID)
		}
		s.scheduler.wakeNow()
		w.WriteHeader(http.StatusOK)
		return
	case "selected":
		// selection changed: full resync is the simplest correct answer
		s.scheduler.requestSync()
		w.WriteHeader(http.StatusOK)
		return
	default:
		w.WriteHeader(http.StatusOK)
		return
	}
	for _, rp := range repos {
		if err := upsertRepo(ctx, q, ev.Installation.ID, rp.githubRepo()); err != nil {
			slog.Error("webhook: upsert repo", "repo", rp.FullName, "error", err)
		}
	}
	s.scheduler.requestSync()
	w.WriteHeader(http.StatusOK)
}

type repoPayload struct {
	ID         int64  `json:"id"`
	FullName   string `json:"full_name"`
	Name       string `json:"name"`
	Owner      owner  `json:"owner"`
	Visibility string `json:"visibility"`
	// Private is all some payloads carry (installation_repositories).
	Private       *bool  `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

func (rp repoPayload) githubRepo() githubRepo {
	return githubRepo{
		ID: rp.ID, FullName: rp.FullName, Name: rp.Name, Owner: rp.Owner.Login,
		Visibility: rp.Visibility, Private: rp.Private, DefaultBranch: rp.DefaultBranch,
	}
}

// handleRepositoryEvent: visibility changes re-route immediately (PRD §7).
func (s *Server) handleRepositoryEvent(w http.ResponseWriter, r *http.Request, body []byte) {
	ctx := r.Context()
	var ev struct {
		Action     string      `json:"action"`
		Repository repoPayload `json:"repository"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	q := dbgen.New(s.DB)
	switch ev.Action {
	case "publicized", "privatized":
		vis := "private"
		if ev.Action == "publicized" {
			vis = "public"
		}
		_ = q.SetRepoVisibility(ctx, dbgen.SetRepoVisibilityParams{
			Visibility: vis, FullName: ev.Repository.FullName, Visibility_2: vis,
		})
		s.scheduler.wakeNow()
	case "renamed", "transferred":
		_ = q.SetRepoName(ctx, dbgen.SetRepoNameParams{
			FullName: ev.Repository.FullName, Owner: ev.Repository.Owner.Login,
			Name: ev.Repository.Name, ID: ev.Repository.ID,
		})
	}
	w.WriteHeader(http.StatusOK)
}
