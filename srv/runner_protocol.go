package srv

// A minimal client for GitHub's self-hosted runner protocol. The relay job
// is answered this way: tiny-ci mints a one-job JIT runner, speaks the
// protocol itself, and completes the job with a `runner` output. No VM
// boots and no hosted minutes are billed (docs/relay.md).
//
// The protocol has no public spec. The shapes below match what
// actions/runner and RelayRunner's pick runner send.

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const runnerUserAgent = "tiny-ci-relay/0.1"

// runnerVersion is reported to GitHub. GitHub refuses jobs to runners more
// than a few weeks behind; this is a recent actions/runner release.
const runnerVersion = "2.329.0"

type jitFiles map[string]string

type jitRunnerFile struct {
	AgentID     json.Number `json:"agentId"`
	AgentName   string      `json:"agentName"`
	ServerURL   string      `json:"serverUrl"`
	ServerURLV2 string      `json:"serverUrlV2"`
	// GitHub has used both casings.
	AgentIDAlt   json.Number `json:"AgentId"`
	AgentNameAlt string      `json:"AgentName"`
	ServerURLV2A string      `json:"ServerUrlV2"`
}

type jitCredsFile struct {
	Data struct {
		ClientID         string `json:"clientId"`
		AuthorizationURL string `json:"authorizationUrl"`
		ClientIDAlt      string `json:"ClientId"`
		AuthorizationAlt string `json:"AuthorizationUrl"`
	} `json:"data"`
	DataAlt struct {
		ClientID         string `json:"ClientId"`
		AuthorizationURL string `json:"AuthorizationUrl"`
	} `json:"Data"`
}

type jitRSAParams struct {
	D        string `json:"d"`
	DP       string `json:"dp"`
	DQ       string `json:"dq"`
	Exponent string `json:"exponent"`
	InverseQ string `json:"inverseQ"`
	Modulus  string `json:"modulus"`
	P        string `json:"p"`
	Q        string `json:"q"`
}

type jitConfig struct {
	AgentID          string
	AgentName        string
	ServerURL        string
	ClientID         string
	AuthorizationURL string
	Key              *rsa.PrivateKey
}

type runnerJobRequest struct {
	RunnerRequestID   string `json:"runner_request_id"`
	RunServiceURL     string `json:"run_service_url"`
	BillingOwnerID    string `json:"billing_owner_id"`
	ShouldAcknowledge *bool  `json:"should_acknowledge"`
}

type claimedJob struct {
	JobID          string
	PlanID         string
	BillingOwnerID string
	Token          string
	ServiceURL     string
}

type runnerClient struct {
	jit     jitConfig
	http    *http.Client
	token   string
	expires time.Time
	session string
}

func decodeJITConfig(encoded string) (jitConfig, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return jitConfig{}, fmt.Errorf("jit config: %w", err)
	}
	var files jitFiles
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &files); err != nil {
		return jitConfig{}, fmt.Errorf("jit config json: %w", err)
	}
	read := func(name string, out any) error {
		b, err := base64.StdEncoding.DecodeString(files[name])
		if err != nil {
			return fmt.Errorf("jit %s: %w", name, err)
		}
		return json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), out)
	}
	var runner jitRunnerFile
	var creds jitCredsFile
	var rsaParams jitRSAParams
	if err := read(".runner", &runner); err != nil {
		return jitConfig{}, err
	}
	if err := read(".credentials", &creds); err != nil {
		return jitConfig{}, err
	}
	if err := read(".credentials_rsaparams", &rsaParams); err != nil {
		return jitConfig{}, err
	}
	key, err := rsaFromJIT(rsaParams)
	if err != nil {
		return jitConfig{}, err
	}
	cfg := jitConfig{
		AgentID:          firstNonEmpty(runner.AgentID.String(), runner.AgentIDAlt.String()),
		AgentName:        firstNonEmpty(runner.AgentName, runner.AgentNameAlt),
		ServerURL:        firstNonEmpty(runner.ServerURLV2, runner.ServerURLV2A, runner.ServerURL),
		ClientID:         firstNonEmpty(creds.Data.ClientID, creds.Data.ClientIDAlt, creds.DataAlt.ClientID),
		AuthorizationURL: firstNonEmpty(creds.Data.AuthorizationURL, creds.Data.AuthorizationAlt, creds.DataAlt.AuthorizationURL),
		Key:              key,
	}
	if cfg.AgentID == "" || cfg.ServerURL == "" || cfg.ClientID == "" || cfg.AuthorizationURL == "" {
		return jitConfig{}, fmt.Errorf("jit config is missing runner credentials")
	}
	return cfg, nil
}

func rsaFromJIT(p jitRSAParams) (*rsa.PrivateKey, error) {
	n, err := b64Int(p.Modulus)
	if err != nil {
		return nil, err
	}
	e, err := b64Int(p.Exponent)
	if err != nil {
		return nil, err
	}
	d, err := b64Int(p.D)
	if err != nil {
		return nil, err
	}
	P, err := b64Int(p.P)
	if err != nil {
		return nil, err
	}
	Q, err := b64Int(p.Q)
	if err != nil {
		return nil, err
	}
	key := &rsa.PrivateKey{
		PublicKey: rsa.PublicKey{N: n, E: int(e.Int64())},
		D:         d,
		Primes:    []*big.Int{P, Q},
	}
	key.Precompute()
	if err := key.Validate(); err != nil {
		return nil, fmt.Errorf("jit rsa key: %w", err)
	}
	return key, nil
}

func b64Int(s string) (*big.Int, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		// GitHub sometimes uses raw URL encoding.
		b, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("rsa param: %w", err)
		}
	}
	return new(big.Int).SetBytes(b), nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" && s != "0" {
			return s
		}
	}
	return ""
}

func newRunnerClient(jit jitConfig) *runnerClient {
	return &runnerClient{
		jit: jit,
		http: &http.Client{
			Timeout: 70 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *runnerClient) accessToken(ctx context.Context) (string, error) {
	if c.token != "" && time.Until(c.expires) > time.Minute {
		return c.token, nil
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.PS256, Key: c.jit.Key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	now := time.Now()
	assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
		Subject:   c.jit.ClientID,
		Issuer:    c.jit.ClientID,
		Audience:  jwt.Audience{c.jit.AuthorizationURL},
		ID:        randomHex(16),
		NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
		IssuedAt:  jwt.NewNumericDate(now.Add(-30 * time.Second)),
		Expiry:    jwt.NewNumericDate(now.Add(5 * time.Minute)),
	}).Serialize()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
		"grant_type":            {"client_credentials"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.jit.AuthorizationURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", runnerUserAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("runner token: HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}), &out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("runner token: empty access_token")
	}
	if out.ExpiresIn == 0 {
		out.ExpiresIn = 300
	}
	c.token = out.AccessToken
	c.expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return c.token, nil
}

func (c *runnerClient) do(ctx context.Context, method, rawURL, token string, body any) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, 0, err
	}
	if token == "" {
		token, err = c.accessToken(ctx)
		if err != nil {
			return nil, 0, err
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", runnerUserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), resp.StatusCode, nil
}

func joinURL(base, path string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

func (c *runnerClient) openSession(ctx context.Context) error {
	id := 0
	fmt.Sscanf(c.jit.AgentID, "%d", &id)
	raw, status, err := c.do(ctx, http.MethodPost, joinURL(c.jit.ServerURL, "session"), "", map[string]any{
		"ownerName": runnerUserAgent,
		"agent": map[string]any{
			"id": id, "name": c.jit.AgentName, "version": runnerVersion, "osDescription": "tiny-ci relay",
		},
		"useFipsEncryption": false,
	})
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("runner session: HTTP %d: %s", status, clip(string(raw), 200))
	}
	var out struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.SessionID == "" {
		return fmt.Errorf("runner session: no sessionId")
	}
	c.session = out.SessionID
	return nil
}

func (c *runnerClient) query() url.Values {
	return url.Values{
		"sessionId":     {c.session},
		"status":        {"Online"},
		"runnerVersion": {runnerVersion},
		"os":            {"Linux"},
		"architecture":  {"X64"},
		"disableUpdate": {"true"},
	}
}

func (c *runnerClient) poll(ctx context.Context) (*runnerJobRequest, error) {
	raw, status, err := c.do(ctx, http.MethodGet, joinURL(c.jit.ServerURL, "message")+"?"+c.query().Encode(), "", nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusAccepted || status == http.StatusNoContent || len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("runner poll: HTTP %d: %s", status, clip(string(raw), 200))
	}
	var msg struct {
		MessageType string `json:"messageType"`
		Body        string `json:"body"`
		IV          string `json:"iv"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, err
	}
	if msg.MessageType != "RunnerJobRequest" {
		return nil, nil
	}
	if msg.IV != "" {
		return nil, fmt.Errorf("encrypted job messages are not supported")
	}
	var req runnerJobRequest
	if err := json.Unmarshal([]byte(msg.Body), &req); err != nil {
		return nil, err
	}
	return &req, nil
}

func (c *runnerClient) claim(ctx context.Context, req runnerJobRequest) (claimedJob, error) {
	ack := req.ShouldAcknowledge == nil || *req.ShouldAcknowledge
	if ack {
		raw, status, err := c.do(ctx, http.MethodPost, joinURL(c.jit.ServerURL, "acknowledge")+"?"+c.query().Encode(), "", map[string]any{
			"runnerRequestId": req.RunnerRequestID,
		})
		if err != nil {
			return claimedJob{}, err
		}
		if status < 200 || status > 299 {
			return claimedJob{}, fmt.Errorf("runner acknowledge: HTTP %d: %s", status, clip(string(raw), 200))
		}
	}
	raw, status, err := c.do(ctx, http.MethodPost, joinURL(req.RunServiceURL, "acquirejob"), "", map[string]any{
		"jobMessageId":   req.RunnerRequestID,
		"runnerOS":       "Linux",
		"billingOwnerId": req.BillingOwnerID,
	})
	if err != nil {
		return claimedJob{}, err
	}
	if status < 200 || status > 299 {
		return claimedJob{}, fmt.Errorf("runner acquirejob: HTTP %d: %s", status, clip(string(raw), 200))
	}
	var msg struct {
		JobID          string `json:"jobId"`
		BillingOwnerID string `json:"billingOwnerId"`
		Plan           struct {
			PlanID string `json:"planId"`
		} `json:"plan"`
		Resources struct {
			Endpoints []struct {
				Name          string `json:"name"`
				URL           string `json:"url"`
				Authorization struct {
					Parameters struct {
						AccessToken string `json:"AccessToken"`
					} `json:"parameters"`
				} `json:"authorization"`
			} `json:"endpoints"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return claimedJob{}, err
	}
	out := claimedJob{JobID: msg.JobID, PlanID: msg.Plan.PlanID, BillingOwnerID: msg.BillingOwnerID}
	for _, ep := range msg.Resources.Endpoints {
		if ep.Name == "SystemVssConnection" {
			out.Token = ep.Authorization.Parameters.AccessToken
			out.ServiceURL = ep.URL
			break
		}
	}
	if out.Token == "" || out.ServiceURL == "" {
		return claimedJob{}, fmt.Errorf("job message has no system connection")
	}
	return out, nil
}

func (c *runnerClient) complete(ctx context.Context, job claimedJob, conclusion string, outputs map[string]string, errMsg string) error {
	outs := map[string]any{}
	for k, v := range outputs {
		outs[k] = map[string]any{"value": v, "isSecret": false}
	}
	body := map[string]any{
		"planId":         job.PlanID,
		"jobId":          job.JobID,
		"conclusion":     conclusion,
		"outputs":        outs,
		"billingOwnerId": job.BillingOwnerID,
	}
	if errMsg != "" {
		body["annotations"] = []map[string]any{{
			"level": "FAILURE", "message": errMsg, "isInfrastructureIssue": false,
		}}
	}
	raw, status, err := c.do(ctx, http.MethodPost, joinURL(job.ServiceURL, "completejob"), job.Token, body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		// Retry without annotations: GitHub sometimes rejects them and the
		// job must still finish.
		if errMsg != "" {
			delete(body, "annotations")
			raw, status, err = c.do(ctx, http.MethodPost, joinURL(job.ServiceURL, "completejob"), job.Token, body)
			if err != nil {
				return err
			}
		}
		if status < 200 || status > 299 {
			return fmt.Errorf("runner completejob: HTTP %d: %s", status, clip(string(raw), 200))
		}
	}
	return nil
}

func (c *runnerClient) closeSession(ctx context.Context) {
	if c.session == "" {
		return
	}
	_, _, _ = c.do(ctx, http.MethodDelete, joinURL(c.jit.ServerURL, "session")+"?sessionId="+url.QueryEscape(c.session), "", nil)
	c.session = ""
}

// waitForJob long-polls until GitHub offers a job or wait elapses.
func waitForJob(ctx context.Context, c *runnerClient, wait time.Duration) (*runnerJobRequest, error) {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pollCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		req, err := c.poll(pollCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// A timed-out poll is "no job yet".
			if pollCtx.Err() != nil {
				continue
			}
			return nil, err
		}
		if req != nil {
			return req, nil
		}
	}
	return nil, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// encodeJITConfig builds an encoded JIT config for the fake GitHub used in
// tests and demo mode. Production configs come from GitHub.
func encodeJITConfig(agentID, agentName, serverURL, clientID, authURL string, key *rsa.PrivateKey) (string, error) {
	key.Precompute()
	b64 := func(i *big.Int) string { return base64.StdEncoding.EncodeToString(i.Bytes()) }
	runner, _ := json.Marshal(map[string]any{
		"AgentId": agentID, "AgentName": agentName, "ServerUrlV2": serverURL, "ServerUrl": serverURL,
	})
	creds, _ := json.Marshal(map[string]any{
		"Data": map[string]string{"ClientId": clientID, "AuthorizationUrl": authURL},
	})
	rsaParams, _ := json.Marshal(map[string]string{
		"d": b64(key.D), "dp": b64(key.Precomputed.Dp), "dq": b64(key.Precomputed.Dq),
		"exponent": b64(big.NewInt(int64(key.E))), "inverseQ": b64(key.Precomputed.Qinv),
		"modulus": b64(key.N), "p": b64(key.Primes[0]), "q": b64(key.Primes[1]),
	})
	files := map[string]string{
		".runner":                base64.StdEncoding.EncodeToString(runner),
		".credentials":           base64.StdEncoding.EncodeToString(creds),
		".credentials_rsaparams": base64.StdEncoding.EncodeToString(rsaParams),
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}
