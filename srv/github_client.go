package srv

// GitHub App API client (release-hub's github_client.go shape): app JWTs,
// installation tokens, repo-level JIT runners, run details for the cache
// trust rule, installation/repository sync and app-webhook redelivery.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	defaultGithubAPI = "https://api.github.com"
	defaultGithubWeb = "https://github.com"
)

// The manifest flow requests exactly these (PRD §10): nothing on contents,
// pull requests, issues, secrets or workflows.
var appPermissions = map[string]string{
	"metadata":       "read",
	"actions":        "read",
	"administration": "write",
}

// githubError is a GitHub API failure with a message safe to show.
type githubError struct {
	Status int
	Msg    string
}

func (e *githubError) Error() string { return e.Msg }

var errNoGithubApp = errors.New("connect a GitHub App in Settings → GitHub first")

type githubTokenCache struct {
	mu     sync.Mutex
	tokens map[string]cachedGithubToken
}

type cachedGithubToken struct {
	token   string
	expires time.Time
}

func (c *githubTokenCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.tokens[key]
	if !ok || time.Until(t.expires) < time.Minute {
		return "", false
	}
	return t.token, true
}

func (c *githubTokenCache) put(key, token string, expires time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil || len(c.tokens) > 200 {
		c.tokens = map[string]cachedGithubToken{}
	}
	c.tokens[key] = cachedGithubToken{token: token, expires: expires}
}

func (c *githubTokenCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens = nil
}

// githubDo calls the GitHub REST API. token may be empty (manifest
// conversion), an app JWT or an installation token. Redirects are never
// followed, so credentials can't leak to another host.
func (s *Server) githubDo(ctx context.Context, method, path, token string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.githubAPI+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "tiny-ci")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.githubHTTP.Do(req)
	if err != nil {
		return nil, &githubError{Status: http.StatusBadGateway, Msg: "GitHub is unreachable. Try again later"}
	}
	return resp, nil
}

// githubJSON calls the API and decodes a 2xx JSON reply into out (nil to
// discard). Any other status becomes a githubError carrying GitHub's message.
func (s *Server) githubJSON(ctx context.Context, method, path, token string, body, out any) error {
	resp, err := s.githubDo(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return decodeGithub(resp, method, path, out)
}

func decodeGithub(resp *http.Response, method, path string, out any) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := fmt.Sprintf("GitHub %d on %s %s", resp.StatusCode, method, strings.SplitN(path, "?", 2)[0])
		if e.Message != "" {
			msg += ": " + e.Message
		}
		return &githubError{Status: resp.StatusCode, Msg: msg}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &githubError{Status: http.StatusBadGateway, Msg: "GitHub returned an invalid response"}
	}
	return nil
}

// parseAppKey parses a GitHub App private key (PKCS#1, as GitHub issues
// them, or PKCS#8).
func parseAppKey(pemText []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemText)
	if block == nil {
		return nil, errors.New("GitHub App private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("GitHub App private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GitHub App private key is not RSA")
	}
	return rk, nil
}

// signAppJWT mints the 10-minute JWT that authenticates as the app itself
// (iat backdated a minute for clock drift, as GitHub recommends).
func signAppJWT(appID int64, key crypto.Signer) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	now := time.Now()
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:   strconv.FormatInt(appID, 10),
		IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:   jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}).Serialize()
}

type githubAuth struct {
	app dbgen.GithubApp
	jwt string
}

// appJWTReuse is how long a signed app JWT is reused (it is valid for 10
// minutes; the token cache drops entries with under a minute left).
const appJWTReuse = 8 * time.Minute

// githubAppAuth loads the registered app and an app JWT. The JWT is signed
// once and reused for a few minutes instead of decrypting the key and
// signing on every call. refresh forces a fresh one (after a 401).
func (s *Server) githubAppAuth(ctx context.Context, refresh bool) (githubAuth, error) {
	app, err := dbgen.New(s.DB).GetGithubApp(ctx)
	if err != nil {
		return githubAuth{}, errNoGithubApp
	}
	key := fmt.Sprintf("jwt:%d", app.AppID)
	if !refresh {
		if tok, ok := s.githubTokens.get(key); ok {
			return githubAuth{app: app, jwt: tok}, nil
		}
	}
	pemText, err := decryptSecret(app.PrivateKey)
	if err != nil {
		return githubAuth{}, fmt.Errorf("GitHub App private key: %w", err)
	}
	pk, err := parseAppKey(pemText)
	if err != nil {
		return githubAuth{}, err
	}
	tok, err := signAppJWT(app.AppID, pk)
	if err != nil {
		return githubAuth{}, err
	}
	s.githubTokens.put(key, tok, time.Now().Add(appJWTReuse+time.Minute))
	return githubAuth{app: app, jwt: tok}, nil
}

// unauthorized reports whether err is GitHub refusing the credential, the
// one failure worth a single retry with a freshly minted one (a cached
// token can be revoked early, e.g. after the app's key is rotated).
func unauthorized(err error) bool {
	var ge *githubError
	return errors.As(err, &ge) && ge.Status == http.StatusUnauthorized
}

// appCall calls the API as the app itself (JWT), retrying once with a
// freshly signed JWT on 401.
func (s *Server) appCall(ctx context.Context, method, path string, body, out any) error {
	auth, err := s.githubAppAuth(ctx, false)
	if err != nil {
		return err
	}
	err = s.githubJSON(ctx, method, path, auth.jwt, body, out)
	if !unauthorized(err) {
		return err
	}
	if auth, err = s.githubAppAuth(ctx, true); err != nil {
		return err
	}
	return s.githubJSON(ctx, method, path, auth.jwt, body, out)
}

// installationCall calls the API as an installation, retrying once with a
// freshly minted installation token on 401. A 401 means GitHub did not act
// on the request, so the retry is safe for writes too.
func (s *Server) installationCall(ctx context.Context, installationID int64, method, path string, body, out any) error {
	token, err := s.installationToken(ctx, installationID, false)
	if err != nil {
		return err
	}
	err = s.githubJSON(ctx, method, path, token, body, out)
	if !unauthorized(err) {
		return err
	}
	if token, err = s.installationToken(ctx, installationID, true); err != nil {
		return err
	}
	return s.githubJSON(ctx, method, path, token, body, out)
}

// installationToken mints (or reuses) an installation token with the
// permissions tiny-ci needs: runner administration, actions read and repo
// metadata. Minted on demand, cached in memory only, never stored.
func (s *Server) installationToken(ctx context.Context, installationID int64, refresh bool) (string, error) {
	key := fmt.Sprintf("inst:%d", installationID)
	if !refresh {
		if t, ok := s.githubTokens.get(key); ok {
			return t, nil
		}
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	body := map[string]any{"permissions": map[string]string{
		"metadata":       "read",
		"actions":        "read",
		"administration": "write",
	}}
	if err := s.appCall(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installationID), body, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", &githubError{Status: http.StatusBadGateway, Msg: "GitHub returned no installation token"}
	}
	s.githubTokens.put(key, out.Token, out.ExpiresAt)
	return out.Token, nil
}

// ---- runners ----

// mintJITRunner creates a repo-level, one-job runner registration and
// returns its encoded JIT config (GH-3). name becomes the runner name seen
// in GitHub and in the in_progress webhook.
func (s *Server) mintJITRunner(ctx context.Context, installationID int64, owner, repo, name, label string) (runnerID int64, jitConfig string, err error) {
	var out struct {
		Runner struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"runner"`
		EncodedJITConfig string `json:"encoded_jit_config"`
		ExpiresIn        int    `json:"expires_in"`
	}
	body := map[string]any{
		"name":            name,
		"runner_group_id": 1, // the repo's default runner group
		"labels":          []string{label},
		"work_folder":     "_work",
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runners/generate-jitconfig", owner, repo)
	if err := s.installationCall(ctx, installationID, http.MethodPost, path, body, &out); err != nil {
		return 0, "", err
	}
	if out.EncodedJITConfig == "" {
		return 0, "", &githubError{Status: http.StatusBadGateway, Msg: "GitHub returned no JIT config"}
	}
	return out.Runner.ID, out.EncodedJITConfig, nil
}

// deleteRunnerRecord removes a runner registration that GitHub has not
// already cleaned up (the ephemeral runner deregisters itself after its
// job; this is the fallback).
func (s *Server) deleteRunnerRecord(ctx context.Context, installationID int64, owner, repo string, runnerID int64) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/runners/%d", owner, repo, runnerID)
	if err := s.installationCall(ctx, installationID, http.MethodDelete, path, nil, nil); err != nil {
		var ge *githubError
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			return nil // already gone
		}
		return err
	}
	return nil
}

// ---- run details (cache trust input, PRD §7/§8) ----

type runContext struct {
	Event          string
	HeadBranch     string
	HeadRepo       string // fork's full name when the run is a fork PR
	HeadSHA        string
	TargetFullName string
}

// getRunContext fetches what tiny-ci needs to decide fork/trust from the
// run, not from anything a job reports: the event, head branch, and which
// repository the head commit lives in. A fork PR has head_repository ≠ the
// target repo.
func (s *Server) getRunContext(ctx context.Context, installationID int64, owner, repo string, runID int64) (runContext, error) {
	var out struct {
		Event          string `json:"event"`
		HeadBranch     string `json:"head_branch"`
		HeadSha        string `json:"head_sha"`
		HeadRepository struct {
			FullName string `json:"full_name"`
		} `json:"head_repository"`
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", owner, repo, runID)
	if err := s.installationCall(ctx, installationID, http.MethodGet, path, nil, &out); err != nil {
		return runContext{}, err
	}
	return runContext{
		Event:          out.Event,
		HeadBranch:     out.HeadBranch,
		HeadRepo:       out.HeadRepository.FullName,
		HeadSHA:        out.HeadSha,
		TargetFullName: owner + "/" + repo,
	}, nil
}

// ---- installations and repositories ----

type githubInstallation struct {
	ID    int64 `json:"id"`
	Accnt struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

// listInstallations returns every installation of the app (JWT auth),
// following pages: an account with more than 100 installations must not
// lose the rest from the resync.
func (s *Server) listInstallations(ctx context.Context) ([]githubInstallation, error) {
	var all []githubInstallation
	for page := 1; page <= 50; page++ {
		var out []githubInstallation
		if err := s.appCall(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=100&page=%d", page), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < 100 {
			break
		}
	}
	return all, nil
}

type githubRepo struct {
	ID            int64
	FullName      string
	Name          string
	Owner         string
	Visibility    string
	Private       *bool // used when Visibility is absent
	DefaultBranch string
}

// listInstallationRepos returns the repositories an installation covers
// (upsertRepo normalizes them).
func (s *Server) listInstallationRepos(ctx context.Context, installationID int64) ([]githubRepo, error) {
	repos := make([]githubRepo, 0, 100)
	for page := 1; page <= 50; page++ {
		var out struct {
			TotalCount   int `json:"total_count"`
			Repositories []struct {
				ID            int64                  `json:"id"`
				FullName      string                 `json:"full_name"`
				Name          string                 `json:"name"`
				Owner         struct{ Login string } `json:"owner"`
				Visibility    string                 `json:"visibility"`
				Private       *bool                  `json:"private"`
				DefaultBranch string                 `json:"default_branch"`
			} `json:"repositories"`
		}
		if err := s.installationCall(ctx, installationID, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			repos = append(repos, githubRepo{
				ID: r.ID, FullName: r.FullName, Name: r.Name, Owner: r.Owner.Login,
				Visibility: r.Visibility, Private: r.Private, DefaultBranch: r.DefaultBranch,
			})
		}
		if page*100 >= out.TotalCount || len(out.Repositories) == 0 {
			break
		}
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].FullName < repos[j].FullName })
	return repos, nil
}

// ---- app webhook redelivery (GH-4: recover from missed deliveries) ----

type appDelivery struct {
	ID         int64  `json:"id"`
	GUID       string `json:"guid"` // the X-GitHub-Delivery id, shared by redeliveries
	Event      string `json:"event"`
	StatusCode int    `json:"status_code"`
}

// maxDeliveryAttempts: a delivery that failed this often is left alone.
const maxDeliveryAttempts = 3

// deliveriesToRetry picks one attempt id per failed delivery (the list is
// newest first): never a delivery that succeeded on any attempt or that
// tiny-ci already processed, and not after maxDeliveryAttempts failures.
func deliveriesToRetry(list []appDelivery, processed func(guid string) bool) []int64 {
	type agg struct {
		latest   int64
		failures int
		ok       bool
	}
	byGUID := map[string]*agg{}
	var order []string
	for _, d := range list {
		key := d.GUID
		if key == "" {
			key = fmt.Sprint("id:", d.ID)
		}
		a := byGUID[key]
		if a == nil {
			a = &agg{latest: d.ID}
			byGUID[key] = a
			order = append(order, key)
		}
		if d.StatusCode < 400 {
			a.ok = true
		} else {
			a.failures++
		}
	}
	var out []int64
	for _, key := range order {
		a := byGUID[key]
		if a.ok || a.failures >= maxDeliveryAttempts || processed(key) {
			continue
		}
		out = append(out, a.latest)
	}
	return out
}

// redeliverFailedDeliveries asks GitHub to redeliver recent failed app
// webhook deliveries. Called on start and every few minutes by the
// scheduler's reconcile loop.
func (s *Server) redeliverFailedDeliveries(ctx context.Context) (int, error) {
	var out []appDelivery
	if err := s.appCall(ctx, http.MethodGet, "/app/hook/deliveries?per_page=50", nil, &out); err != nil {
		if errors.Is(err, errNoGithubApp) {
			return 0, nil
		}
		return 0, err
	}
	q := dbgen.New(s.DB)
	processed := func(guid string) bool {
		n, err := q.DeliverySeen(ctx, guid)
		return err == nil && n > 0
	}
	redelivered := 0
	for _, id := range deliveriesToRetry(out, processed) {
		path := fmt.Sprintf("/app/hook/deliveries/%d/attempts", id)
		if err := s.appCall(ctx, http.MethodPost, path, nil, nil); err != nil {
			return redelivered, err
		}
		redelivered++
	}
	return redelivered, nil
}
