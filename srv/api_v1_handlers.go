package srv

// /api/v1 handlers. The wire types are pinned by web/src/lib/types.ts —
// change the two together (docs/development.md).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// ---- auth ----

func (s *Server) handleV1SetupStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"setupNeeded": s.setupNeeded()})
}

func (s *Server) handleV1Setup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.Password) < 8 {
		writeErr(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if !s.setupNeeded() {
		writeErr(w, http.StatusForbidden, "the admin password is already set")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(body.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "hash password")
		return
	}
	// The check above is a fast path; the claim is the decision. Two
	// racing first-run requests must not both "win" with the later one
	// silently replacing the earlier password.
	claimed, err := dbgen.New(s.DB).ClaimConfig(r.Context(), dbgen.ClaimConfigParams{
		Key: "admin_password_hash", Value: string(hash), UpdatedAt: time.Now(),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	if claimed == 0 {
		writeErr(w, http.StatusForbidden, "the admin password is already set")
		return
	}
	s.audit(r.Context(), "admin", "setup", "admin password set")
	if err := s.setSession(w, r); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": adminUser})
}

func (s *Server) handleV1Login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ok, wait := s.checkPassword(r, body.Password)
	if wait > 0 {
		writeThrottled(w, wait)
		return
	}
	if !ok {
		writeEnvelopeErr(w, http.StatusUnauthorized, "BAD_CREDENTIALS", "Wrong password.")
		return
	}
	if err := s.setSession(w, r); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": adminUser})
}

func (s *Server) handleV1Logout(w http.ResponseWriter, r *http.Request) {
	s.clearSession(w, r)
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) handleV1Me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, adminUser)
}

func (s *Server) handleV1ChangePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ok, wait := s.checkPassword(r, body.Current)
	if wait > 0 {
		writeThrottled(w, wait)
		return
	}
	if !ok {
		writeErr(w, http.StatusForbidden, "current password is wrong")
		return
	}
	if len(body.Next) < 8 {
		writeErr(w, http.StatusBadRequest, "new password must be at least 8 characters")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(body.Next), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "hash password")
		return
	}
	if err := s.setConfig(r.Context(), "admin_password_hash", string(hash)); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	// Every other session ends with the old password. This one stays: a
	// fresh cookie would race the dashboard's background polls, which
	// would see a revoked session and sign the user out.
	current := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		current = hashToken(c.Value)
	}
	if err := dbgen.New(s.DB).DeleteOtherSessions(r.Context(), current); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "password.change", "other sessions signed out")
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) setConfig(ctx context.Context, key, value string) error {
	return dbgen.New(s.DB).SetConfig(ctx, dbgen.SetConfigParams{Key: key, Value: value, UpdatedAt: time.Now()})
}

// ---- jobs ----

func (s *Server) backendNames(ctx context.Context) map[int64]string {
	names := map[int64]string{}
	rows, err := dbgen.New(s.DB).ListBackendNames(ctx)
	if err != nil {
		return names
	}
	for _, b := range rows {
		names[b.ID] = b.Name
	}
	return names
}

func (s *Server) hostNames(ctx context.Context) (backends, providers map[int64]string) {
	backends = s.backendNames(ctx)
	providers = map[int64]string{}
	rows, err := dbgen.New(s.DB).ListProviders(ctx)
	if err != nil {
		return backends, providers
	}
	for _, p := range rows {
		providers[p.ID] = p.Name
	}
	return backends, providers
}

func (s *Server) handleV1Jobs(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	limit := int64(100)
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.ParseInt(l, 10, 64); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	jobs, err := q.ListJobs(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	stats, err := q.JobStats(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	backends, providers := s.hostNames(r.Context())
	rows := make([]jobRow, 0, len(jobs))
	for _, j := range jobs {
		rows = append(rows, toJobRowNamed(j, backends, providers))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs": rows,
		"stats": jobStatsRow{
			Queued: stats.Queued, Active: stats.Active,
			Succeeded: stats.Succeeded, Failed: stats.Failed,
		},
	})
}

func (s *Server) handleV1JobDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad job id")
		return
	}
	q := dbgen.New(s.DB)
	job, err := q.GetJob(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such job")
		return
	}
	var inst *dbgen.Instance
	if job.InstanceID != nil {
		if row, err := q.GetInstance(r.Context(), *job.InstanceID); err == nil {
			inst = &row
		}
	}
	events, _ := q.ListJobEvents(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{
		"job": func() jobDetailRow {
			b, p := s.hostNames(r.Context())
			return toJobDetailNamed(job, b, p, inst, events)
		}(),
	})
}

// ---- router ----

func (s *Server) handleV1Routes(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	routes, err := q.ListRoutes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	rows := make([]routeRow, 0, len(routes))
	for _, rt := range routes {
		rows = append(rows, toRouteRow(rt))
	}
	// Backend briefs for the editor's selects.
	brief := []routerBackendRow{}
	backends, _ := q.ListBackends(r.Context())
	for _, b := range backends {
		if b.Kind == kindSession {
			continue // never a rule's host
		}
		brief = append(brief, routerBackendRow{ID: b.ID, Name: b.Name, Kind: b.Kind, Arch: b.Arch, Slots: b.Slots})
	}
	providers := []providerRow{}
	if list, err := q.ListProviders(r.Context()); err == nil {
		for _, p := range list {
			live, _ := q.CountLiveProviderJobs(r.Context(), &p.ID)
			providers = append(providers, toProviderRow(p, live))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"routes": rows, "backends": brief, "providers": providers})
}

type routeBody struct {
	MatchRepo           string         `json:"matchRepo"`
	MatchVisibility     string         `json:"matchVisibility"`
	MatchProfile        string         `json:"matchProfile"`
	Backends            []routeBackend `json:"backends"`
	OverflowWaitSeconds int64          `json:"overflowWaitSeconds"`
	Strategy            string         `json:"strategy"`
	Providers           []int64        `json:"providers"`
}

func (in routeBody) validate() error {
	if in.MatchVisibility != "" && in.MatchVisibility != "public" && in.MatchVisibility != "private" {
		return errors.New("visibility must be public, private or empty")
	}
	if in.MatchRepo != "" && strings.ContainsAny(in.MatchRepo, " \t'\"") {
		return errors.New("repository match must be owner/name, owner/* or empty")
	}
	if len(in.Backends) == 0 && len(in.Providers) == 0 {
		return errors.New("a rule needs at least one host or provider")
	}
	if in.OverflowWaitSeconds < 0 || in.OverflowWaitSeconds > 3600 {
		return errors.New("overflow wait must be 0–3600 seconds")
	}
	if in.Strategy != "" && in.Strategy != "ordered" && in.Strategy != "round_robin" {
		return errors.New("strategy must be ordered or round_robin")
	}
	return nil
}

func (s *Server) handleV1CreateRoute(w http.ResponseWriter, r *http.Request) {
	var in routeBody
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := in.validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := dbgen.New(s.DB)
	routes, err := q.ListRoutes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	position := int64(len(routes))
	backendsJSON, _ := json.Marshal(in.Backends)
	providersJSON, _ := json.Marshal(in.Providers)
	strategy := in.Strategy
	if strategy == "" {
		strategy = "ordered"
	}
	res, err := q.CreateRoute(r.Context(), dbgen.CreateRouteParams{
		Position: position, MatchRepo: in.MatchRepo, MatchVisibility: in.MatchVisibility,
		MatchProfile: in.MatchProfile, BackendsJson: string(backendsJSON),
		OverflowWaitSeconds: in.OverflowWaitSeconds, Strategy: strategy, ProvidersJson: string(providersJSON),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	id, _ := res.LastInsertId()
	rt, err := q.GetRoute(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "route.create", in.MatchRepo)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"route": toRouteRow(rt)})
}

func (s *Server) handleV1UpdateRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad route id")
		return
	}
	var in routeBody
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := in.validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := dbgen.New(s.DB)
	backendsJSON, _ := json.Marshal(in.Backends)
	providersJSON, _ := json.Marshal(in.Providers)
	strategy := in.Strategy
	if strategy == "" {
		strategy = "ordered"
	}
	if err := q.UpdateRoute(r.Context(), dbgen.UpdateRouteParams{
		MatchRepo: in.MatchRepo, MatchVisibility: in.MatchVisibility, MatchProfile: in.MatchProfile,
		BackendsJson: string(backendsJSON), OverflowWaitSeconds: in.OverflowWaitSeconds,
		Strategy: strategy, ProvidersJson: string(providersJSON), ID: id,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	rt, err := q.GetRoute(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such route")
		return
	}
	s.audit(r.Context(), "admin", "route.update", in.MatchRepo)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"route": toRouteRow(rt)})
}

func (s *Server) handleV1DeleteRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad route id")
		return
	}
	q := dbgen.New(s.DB)
	if err := q.DeleteRoute(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.renumberRoutes(r.Context())
	s.audit(r.Context(), "admin", "route.delete", "")
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) handleV1MoveRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad route id")
		return
	}
	var body struct {
		Direction string `json:"direction"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Direction != "up" && body.Direction != "down" {
		writeErr(w, http.StatusBadRequest, "direction must be up or down")
		return
	}
	q := dbgen.New(s.DB)
	routes, err := q.ListRoutes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	idx := -1
	for i, rt := range routes {
		if rt.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeErr(w, http.StatusNotFound, "no such route")
		return
	}
	swap := idx - 1
	if body.Direction == "down" {
		swap = idx + 1
	}
	if swap < 0 || swap >= len(routes) {
		writeJSON(w, http.StatusOK, s.allRoutes(q, r))
		return
	}
	routes[idx], routes[swap] = routes[swap], routes[idx]
	for i, rt := range routes {
		_ = q.SetRoutePosition(r.Context(), dbgen.SetRoutePositionParams{Position: int64(i), ID: rt.ID})
	}
	s.audit(r.Context(), "admin", "route.move", body.Direction)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, s.allRoutes(q, r))
}

func (s *Server) allRoutes(q *dbgen.Queries, r *http.Request) map[string]any {
	routes, err := q.ListRoutes(r.Context())
	if err != nil {
		return map[string]any{"routes": []routeRow{}}
	}
	rows := make([]routeRow, 0, len(routes))
	for _, rt := range routes {
		rows = append(rows, toRouteRow(rt))
	}
	return map[string]any{"routes": rows}
}

// renumberRoutes keeps positions dense (0..n-1) after deletes.
func (s *Server) renumberRoutes(ctx context.Context) {
	q := dbgen.New(s.DB)
	routes, err := q.ListRoutes(ctx)
	if err != nil {
		return
	}
	for i, rt := range routes {
		if rt.Position != int64(i) {
			_ = q.SetRoutePosition(ctx, dbgen.SetRoutePositionParams{Position: int64(i), ID: rt.ID})
		}
	}
}

// ---- backends ----

func (s *Server) handleV1Backends(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	rows, err := q.ListBackends(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	instances, _ := q.ListInstances(r.Context())
	inUse := map[int64]int64{}
	for _, inst := range instances {
		inUse[inst.BackendID]++
	}
	agents, _ := q.ListAgents(r.Context())
	out := make([]backendRow, 0, len(rows))
	for _, b := range rows {
		if b.Kind == kindSession {
			continue // listed by /sessions
		}
		out = append(out, toBackendRow(b, inUse[b.ID], agents))
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": out})
}

type backendInput struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Slots         *int64 `json:"slots"`
	Arch          string `json:"arch"`
	SpendCapCents *int64 `json:"spendCapCents"`
	Token         string `json:"token"`
	Enabled       *bool  `json:"enabled"`
}

func (s *Server) handleV1CreateBackend(w http.ResponseWriter, r *http.Request) {
	var in backendInput
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 60 {
		writeErr(w, http.StatusBadRequest, "name is required (max 60 chars)")
		return
	}
	if in.Kind != "exedev" && in.Kind != "agent" && in.Kind != "sshgift" {
		writeErr(w, http.StatusBadRequest, "kind must be exedev, sshgift or agent")
		return
	}
	if in.Kind == "sshgift" {
		// ssh.gift only provides x86_64 VMs and is free / tokenless.
		in.Arch = "amd64"
	} else if in.Arch == "" {
		in.Arch = "either"
	}
	if in.Arch != "arm64" && in.Arch != "amd64" && in.Arch != "either" {
		writeErr(w, http.StatusBadRequest, "arch must be arm64, amd64 or either")
		return
	}
	slots := int64(2)
	if in.Slots != nil && *in.Slots > 0 {
		slots = *in.Slots
	}
	var spendCap int64
	if in.Kind == "exedev" && in.SpendCapCents != nil && *in.SpendCapCents >= 0 {
		spendCap = *in.SpendCapCents
	}
	var sealed *string
	if in.Kind == "exedev" {
		if in.Token == "" {
			writeErr(w, http.StatusBadRequest, "an exe.dev API token is required (ssh exe.dev ssh-key generate-api-key --cmds=new,cp,ls,ssh,rm --tag=tiny-ci)")
			return
		}
		enc, err := encryptSecret([]byte(in.Token))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		sealed = &enc
	}
	q := dbgen.New(s.DB)
	res, err := q.CreateBackend(r.Context(), dbgen.CreateBackendParams{
		Kind: in.Kind, Name: in.Name, Slots: slots, Arch: in.Arch,
		SpendCapCents: spendCap, SealedToken: sealed,
	})
	if err != nil {
		writeErr(w, http.StatusConflict, "a host with that name exists")
		return
	}
	id, _ := res.LastInsertId()
	s.audit(r.Context(), "admin", "backend.create", in.Name)
	_ = s.scheduler.reloadBackends()
	s.scheduler.wakeNow()

	var joinCode string
	if in.Kind == "agent" {
		code, err := s.createJoinCode(r.Context(), id)
		if err == nil {
			joinCode = code
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backendId": id, "joinCode": joinCode})
}

// createJoinCode mints a single-use agent join code (15 minutes).
func (s *Server) createJoinCode(ctx context.Context, backendID int64) (string, error) {
	code, err := randomToken("join")
	if err != nil {
		return "", err
	}
	err = dbgen.New(s.DB).CreateJoinCode(ctx, dbgen.CreateJoinCodeParams{
		CodeHash: hashToken(code), BackendID: backendID, ExpiresAt: time.Now().Add(15 * time.Minute),
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

func (s *Server) handleV1UpdateBackend(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad host id")
		return
	}
	var in backendInput
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := dbgen.New(s.DB)
	b, err := q.GetBackend(r.Context(), id)
	if err != nil || b.Kind == kindSession {
		writeErr(w, http.StatusNotFound, "no such host")
		return
	}
	if name := strings.TrimSpace(in.Name); name != "" {
		if len(name) > 60 {
			writeErr(w, http.StatusBadRequest, "name is required (max 60 chars)")
			return
		}
		b.Name = name
	}
	if in.Slots != nil && *in.Slots > 0 {
		b.Slots = *in.Slots
	}
	if b.Kind == "sshgift" {
		b.Arch = "amd64"
		b.SpendCapCents = 0
	} else if in.Arch != "" {
		if in.Arch != "arm64" && in.Arch != "amd64" && in.Arch != "either" {
			writeErr(w, http.StatusBadRequest, "arch must be arm64, amd64 or either")
			return
		}
		b.Arch = in.Arch
	}
	if b.Kind != "sshgift" && in.SpendCapCents != nil && *in.SpendCapCents >= 0 {
		b.SpendCapCents = *in.SpendCapCents
	}
	enabled := b.Enabled
	if in.Enabled != nil {
		if *in.Enabled {
			enabled = 1
		} else {
			enabled = 0
		}
	}
	if err := q.UpdateBackend(r.Context(), dbgen.UpdateBackendParams{
		Name: b.Name, Enabled: enabled, Slots: b.Slots, Arch: b.Arch,
		SpendCapCents: b.SpendCapCents, ID: b.ID,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	if in.Token != "" && b.Kind == "exedev" {
		enc, err := encryptSecret([]byte(in.Token))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := q.SetBackendToken(r.Context(), dbgen.SetBackendTokenParams{SealedToken: &enc, ID: b.ID}); err != nil {
			writeErr(w, http.StatusInternalServerError, "db error")
			return
		}
		// A new token deserves a clean slate.
		_ = q.SetBackendHealth(r.Context(), dbgen.SetBackendHealthParams{HealthState: "ok", ID: b.ID})
	}
	s.audit(r.Context(), "admin", "backend.update", b.Name)
	_ = s.scheduler.reloadBackends()
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// dropBackendFromRoutes removes a deleted backend from every rule.
func (s *Server) dropBackendFromRoutes(ctx context.Context, q *dbgen.Queries, backendID int64) error {
	rows, err := q.ListRoutes(ctx)
	if err != nil {
		return err
	}
	for _, rt := range rows {
		list := parseRouteBackends(rt.BackendsJson)
		before := len(list)
		kept := list[:0]
		for _, rb := range list {
			if rb.BackendID != backendID {
				kept = append(kept, rb)
			}
		}
		if len(kept) == before {
			continue
		}
		raw, _ := json.Marshal(kept)
		if err := q.UpdateRoute(ctx, dbgen.UpdateRouteParams{
			MatchRepo: rt.MatchRepo, MatchVisibility: rt.MatchVisibility, MatchProfile: rt.MatchProfile,
			BackendsJson: string(raw), OverflowWaitSeconds: rt.OverflowWaitSeconds,
			Strategy: rt.Strategy, ProvidersJson: rt.ProvidersJson, ID: rt.ID,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleV1DeleteBackend(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad host id")
		return
	}
	q := dbgen.New(s.DB)
	// Refuse while instances are live on it.
	instances, _ := q.ListLiveInstancesByBackend(r.Context(), id)
	if len(instances) > 0 {
		writeErr(w, http.StatusConflict, fmt.Sprintf("%d VMs are still live on this host", len(instances)))
		return
	}
	b, err := q.GetBackend(r.Context(), id)
	if err != nil || b.Kind == kindSession {
		writeErr(w, http.StatusNotFound, "no such host")
		return
	}
	if err := q.DeleteBackend(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	// Rules keep working with their other backends; none points at a
	// backend that no longer exists.
	if err := s.dropBackendFromRoutes(r.Context(), q, id); err != nil {
		slog.Error("backend delete: rules not updated", "backend", id, "error", err)
	}
	s.audit(r.Context(), "admin", "backend.delete", b.Name)
	_ = s.scheduler.reloadBackends()
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) handleV1JoinCode(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad host id")
		return
	}
	b, err := dbgen.New(s.DB).GetBackend(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such host")
		return
	}
	if b.Kind != "agent" {
		writeErr(w, http.StatusBadRequest, "join codes exist for Mac hosts only")
		return
	}
	code, err := s.createJoinCode(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "agent.join_code", b.Name)
	writeJSON(w, http.StatusOK, map[string]any{"code": code})
}

// ---- profiles ----

func (s *Server) handleV1Profiles(w http.ResponseWriter, r *http.Request) {
	rows, err := dbgen.New(s.DB).ListProfiles(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	out := make([]profileRow, 0, len(rows))
	for _, p := range rows {
		out = append(out, toProfileRow(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": out})
}

type profileInput struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	Arch          string `json:"arch"`
	CPU           *int64 `json:"cpu"`
	MemoryMB      *int64 `json:"memoryMb"`
	DiskGB        *int64 `json:"diskGb"`
	MaxJobMinutes *int64 `json:"maxJobMinutes"`
	Image         string `json:"image"`
}

func (p profileInput) validate() error {
	if p.Arch != "" && p.Arch != "arm64" && p.Arch != "amd64" && p.Arch != "either" {
		return errors.New("arch must be arm64, amd64 or either")
	}
	if p.CPU != nil && (*p.CPU < 1 || *p.CPU > 32) {
		return errors.New("cpu must be 1–32")
	}
	if p.MemoryMB != nil && (*p.MemoryMB < 512 || *p.MemoryMB > 131072) {
		return errors.New("memory must be 512 MB – 128 GB")
	}
	if p.DiskGB != nil && (*p.DiskGB < 5 || *p.DiskGB > 512) {
		return errors.New("disk must be 5–512 GB")
	}
	if p.MaxJobMinutes != nil && (*p.MaxJobMinutes < 5 || *p.MaxJobMinutes > 360) {
		return errors.New("max job time must be 5–360 minutes (GitHub's ceiling is 6h)")
	}
	return nil
}

func (s *Server) handleV1CreateProfile(w http.ResponseWriter, r *http.Request) {
	var in profileInput
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := in.validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	name = strings.TrimPrefix(strings.TrimPrefix(name, "tiny-ci-"), "tiny-ci")
	if name == "" || !validProfileName(name) {
		writeErr(w, http.StatusBadRequest, "profile name must be letters, digits and dashes (it becomes runs-on: tiny-ci-<name>)")
		return
	}
	cpu, mem, disk, max := orDefault(in.CPU, 4), orDefault(in.MemoryMB, 8192), orDefault(in.DiskGB, 20), orDefault(in.MaxJobMinutes, 60)
	arch := in.Arch
	if arch == "" {
		arch = "either"
	}
	q := dbgen.New(s.DB)
	if _, err := q.UpsertProfile(r.Context(), dbgen.UpsertProfileParams{
		Name: name, Description: in.Description, Arch: arch, Cpu: cpu, MemoryMb: mem,
		DiskGb: disk, MaxJobMinutes: max, Image: in.Image,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "profile.create", name)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"name": name})
}

func validProfileName(name string) bool {
	// "…-pr-7" would read as a pull request label (labels.go).
	if len(name) > 40 || name == "" || prSuffixRE.MatchString(name) {
		return false
	}
	// Reserved: the relay job and one-time routed labels (labels.go).
	if name == relayProfile || name == "relay" || strings.HasPrefix(name, "r-") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func pathID(r *http.Request) (int64, error) { return strconv.ParseInt(r.PathValue("id"), 10, 64) }

func orDefault(v *int64, def int64) int64 {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

func (s *Server) handleV1UpdateProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var in profileInput
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := in.validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := dbgen.New(s.DB)
	p, err := q.GetProfile(r.Context(), name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	if in.Description != "" {
		p.Description = in.Description
	}
	if in.Arch != "" {
		p.Arch = in.Arch
	}
	if in.CPU != nil {
		p.Cpu = *in.CPU
	}
	if in.MemoryMB != nil {
		p.MemoryMb = *in.MemoryMB
	}
	if in.DiskGB != nil {
		p.DiskGb = *in.DiskGB
	}
	if in.MaxJobMinutes != nil {
		p.MaxJobMinutes = *in.MaxJobMinutes
	}
	if in.Image != "" {
		p.Image = in.Image
	}
	if _, err := q.UpsertProfile(r.Context(), dbgen.UpsertProfileParams{
		Name: p.Name, Description: p.Description, Arch: p.Arch, Cpu: p.Cpu,
		MemoryMb: p.MemoryMb, DiskGb: p.DiskGb, MaxJobMinutes: p.MaxJobMinutes, Image: p.Image,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "profile.update", name)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleV1DeleteProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "default" {
		writeErr(w, http.StatusBadRequest, "the default profile backs runs-on: tiny-ci; it cannot be deleted")
		return
	}
	if err := dbgen.New(s.DB).DeleteProfile(r.Context(), name); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "profile.delete", name)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// ---- caches ----

func (s *Server) handleV1Caches(w http.ResponseWriter, r *http.Request) {
	rows, err := dbgen.New(s.DB).ListCaches(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	backends := s.backendNames(r.Context())
	out := make([]cacheRow, 0, len(rows))
	for _, c := range rows {
		out = append(out, toCacheRow(c, backends))
	}
	writeJSON(w, http.StatusOK, map[string]any{"caches": out})
}

func (s *Server) handleV1DeleteCache(w http.ResponseWriter, r *http.Request) {
	repoID, err1 := strconv.ParseInt(r.PathValue("repoId"), 10, 64)
	backendID, err2 := strconv.ParseInt(r.PathValue("backendId"), 10, 64)
	if err1 != nil || err2 != nil {
		writeErr(w, http.StatusBadRequest, "bad cache id")
		return
	}
	// Phase 3 will also delete the data (APFS dir / object archive).
	if err := dbgen.New(s.DB).DeleteCache(r.Context(), dbgen.DeleteCacheParams{
		RepoID: repoID, BackendID: backendID,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "cache.clear", fmt.Sprintf("repo %d backend %d", repoID, backendID))
	writeJSON(w, http.StatusOK, map[string]any{})
}

// ---- repositories ----

func (s *Server) handleV1Repos(w http.ResponseWriter, r *http.Request) {
	rows, err := dbgen.New(s.DB).ListRepos(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	hr := s.loadHostRouting(r.Context())
	out := make([]repoRow, 0, len(rows))
	for _, rp := range rows {
		out = append(out, hr.repoRow(rp))
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": out})
}

// hostRouting is what the Repositories page needs to tell whether a repo
// allowed on the Mac can actually reach it (hostRouteWarning).
type hostRouting struct {
	rules    []routeRule
	hosts    map[int64]bool
	profiles []string
}

func (s *Server) loadHostRouting(ctx context.Context) hostRouting {
	hr := hostRouting{rules: s.scheduler.loadRoutes(ctx), hosts: map[int64]bool{}}
	q := dbgen.New(s.DB)
	if rows, err := q.ListBackends(ctx); err == nil {
		for _, b := range rows {
			if b.Kind == "agent" {
				hr.hosts[b.ID] = true
			}
		}
	}
	if rows, err := q.ListProfiles(ctx); err == nil {
		for _, p := range rows {
			hr.profiles = append(hr.profiles, p.Name)
		}
	}
	return hr
}

// repoRow is toRepoRow plus the host-route warning. Private repos may use
// a host without the switch, but leaving them on exe.dev is ordinary
// config; only a switch that is on and has no effect is worth a warning.
// A fork-locked repo already says why it is kept off the Mac.
func (hr hostRouting) repoRow(rp dbgen.Repo) repoRow {
	row := toRepoRow(rp)
	if rp.AllowHost == 0 || forkLocked(rp) || len(hr.hosts) == 0 {
		return row
	}
	profiles := row.AllowedProfiles
	if len(profiles) == 0 {
		profiles = hr.profiles
	}
	row.HostRouteWarning = hostRouteWarning(rp.FullName, rp.Visibility, profiles, hr.rules, hr.hosts)
	return row
}

func (s *Server) handleV1UpdateRepo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad repo id")
		return
	}
	var in struct {
		ForkPolicy         *string  `json:"forkPolicy"`
		AllowHost          *bool    `json:"allowHost"`
		AllowSSHGift       *bool    `json:"allowSshgift"`
		AllowSessions      *bool    `json:"allowSessions"`
		CacheWriteBranches []string `json:"cacheWriteBranches"`
		AllowedProfiles    []string `json:"allowedProfiles"`
		ConcurrencyLimit   *int64   `json:"concurrencyLimit"`
	}
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q := dbgen.New(s.DB)
	rp, err := q.GetRepo(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such repository")
		return
	}
	if in.ForkPolicy != nil {
		switch *in.ForkPolicy {
		case "sandbox", "refuse", "allow":
			rp.ForkPolicy = *in.ForkPolicy
		default:
			writeErr(w, http.StatusBadRequest, "fork policy must be sandbox, refuse or allow")
			return
		}
	}
	if in.AllowHost != nil {
		if *in.AllowHost {
			rp.AllowHost = 1
		} else {
			rp.AllowHost = 0
		}
	}
	if in.AllowSSHGift != nil {
		if *in.AllowSSHGift {
			if rp.Visibility != "public" {
				writeErr(w, http.StatusBadRequest, "ssh.gift can only be enabled for public repositories")
				return
			}
			rp.AllowSshgift = 1
		} else {
			rp.AllowSshgift = 0
		}
	}
	if in.AllowSessions != nil {
		rp.AllowSessions = 0
		if *in.AllowSessions {
			rp.AllowSessions = 1
		}
	}
	if in.CacheWriteBranches != nil {
		raw, _ := json.Marshal(in.CacheWriteBranches)
		rp.CacheWriteBranches = string(raw)
	}
	if in.AllowedProfiles != nil {
		raw, _ := json.Marshal(in.AllowedProfiles)
		rp.AllowedProfiles = string(raw)
	}
	if in.ConcurrencyLimit != nil && *in.ConcurrencyLimit >= 0 {
		rp.ConcurrencyLimit = *in.ConcurrencyLimit
	}
	if err := q.UpdateRepoSettings(r.Context(), dbgen.UpdateRepoSettingsParams{
		ForkPolicy: rp.ForkPolicy, AllowHost: rp.AllowHost, AllowSshgift: rp.AllowSshgift,
		CacheWriteBranches: rp.CacheWriteBranches, AllowedProfiles: rp.AllowedProfiles,
		ConcurrencyLimit: rp.ConcurrencyLimit, AllowSessions: rp.AllowSessions, ID: rp.ID,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "repo.update", rp.FullName)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, s.loadHostRouting(r.Context()).repoRow(rp))
}

// ---- providers ----

func (s *Server) handleV1Providers(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	list, err := q.ListProviders(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	now := time.Now()
	rows := make([]providerRow, 0, len(list))
	for _, p := range list {
		minutes, starts, dayStarts := s.providerUsage(r.Context(), p, now)
		p.UsageMinutes, p.UsageStarts, p.UsageDayStarts = minutes, starts, dayStarts
		live, _ := q.CountLiveProviderJobs(r.Context(), &p.ID)
		rows = append(rows, toProviderRow(p, live))
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": rows})
}

type providerBody struct {
	Name             string            `json:"name"`
	Slug             string            `json:"slug"`
	Enabled          *bool             `json:"enabled"`
	Labels           map[string]string `json:"labels"`
	MonthlyMinuteCap *int64            `json:"monthlyMinuteCap"`
	MonthlyStartCap  *int64            `json:"monthlyStartCap"`
	DailyStartCap    *int64            `json:"dailyStartCap"`
	ConcurrencyLimit *int64            `json:"concurrencyLimit"`
	Priority         *int64            `json:"priority"`
	Weight           *int64            `json:"weight"`
}

func (s *Server) handleV1CreateProvider(w http.ResponseWriter, r *http.Request) {
	var in providerBody
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	if len(in.Labels) == 0 {
		writeErr(w, http.StatusBadRequest, "at least one runs-on label is required")
		return
	}
	slug := strings.TrimSpace(in.Slug)
	if slug == "" {
		slug = slugify(name)
	}
	labels, _ := json.Marshal(in.Labels)
	enabled := int64(0)
	if in.Enabled != nil && *in.Enabled {
		enabled = 1
	}
	res, err := dbgen.New(s.DB).InsertProvider(r.Context(), dbgen.InsertProviderParams{
		Slug: slug, Name: name, Enabled: enabled, LabelsJson: string(labels),
		MonthlyMinuteCap: deref64(in.MonthlyMinuteCap), MonthlyStartCap: deref64(in.MonthlyStartCap),
		DailyStartCap: deref64(in.DailyStartCap), ConcurrencyLimit: deref64(in.ConcurrencyLimit),
		Priority: deref64or(in.Priority, 100), Weight: deref64or(in.Weight, 1), Preset: 0,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "could not add the provider (name or slug already used)")
		return
	}
	id, _ := res.LastInsertId()
	p, err := dbgen.New(s.DB).GetProvider(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "provider.create", name)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"provider": toProviderRow(p, 0)})
}

func (s *Server) handleV1UpdateProvider(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad provider id")
		return
	}
	q := dbgen.New(s.DB)
	p, err := q.GetProvider(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such provider")
		return
	}
	var in providerBody
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.Name != "" {
		p.Name = strings.TrimSpace(in.Name)
	}
	if in.Enabled != nil {
		if *in.Enabled {
			p.Enabled = 1
		} else {
			p.Enabled = 0
		}
	}
	if in.Labels != nil {
		raw, _ := json.Marshal(in.Labels)
		p.LabelsJson = string(raw)
	}
	if in.MonthlyMinuteCap != nil {
		p.MonthlyMinuteCap = *in.MonthlyMinuteCap
	}
	if in.MonthlyStartCap != nil {
		p.MonthlyStartCap = *in.MonthlyStartCap
	}
	if in.DailyStartCap != nil {
		p.DailyStartCap = *in.DailyStartCap
	}
	if in.ConcurrencyLimit != nil {
		p.ConcurrencyLimit = *in.ConcurrencyLimit
	}
	if in.Priority != nil {
		p.Priority = *in.Priority
	}
	if in.Weight != nil {
		p.Weight = *in.Weight
	}
	if err := q.UpdateProvider(r.Context(), dbgen.UpdateProviderParams{
		Name: p.Name, Enabled: p.Enabled, LabelsJson: p.LabelsJson,
		MonthlyMinuteCap: p.MonthlyMinuteCap, MonthlyStartCap: p.MonthlyStartCap,
		DailyStartCap: p.DailyStartCap, ConcurrencyLimit: p.ConcurrencyLimit,
		Priority: p.Priority, Weight: p.Weight, ID: p.ID,
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "provider.update", p.Name)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleV1DeleteProvider(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad provider id")
		return
	}
	q := dbgen.New(s.DB)
	p, err := q.GetProvider(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such provider")
		return
	}
	if p.Preset != 0 {
		writeErr(w, http.StatusBadRequest, "preset providers can be disabled, not deleted")
		return
	}
	if err := q.DeleteProvider(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "provider.delete", p.Name)
	s.scheduler.wakeNow()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func deref64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func deref64or(v *int64, def int64) int64 {
	if v == nil {
		return def
	}
	return *v
}

// ---- github status ----

func (s *Server) handleV1GithubStatus(w http.ResponseWriter, r *http.Request) {
	out := githubStatusRow{BaseURLOk: true}
	// The demo's fake GitHub never calls back: its URL needs no checking.
	if _, err := s.githubBaseURL(); err != nil && !s.demo {
		out.BaseURLOk, out.BaseURLProblem = false, err.Error()
	}
	if app, err := dbgen.New(s.DB).GetGithubApp(r.Context()); err == nil {
		out.Connected, out.AppID, out.Slug = true, &app.AppID, app.Slug
		out.InstallURL = s.githubWeb + "/apps/" + app.Slug + "/installations/new"
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": out})
}
