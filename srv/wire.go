package srv

// The /api/v1 wire types: every payload the UI reads, typed. Each struct
// mirrors one interface in web/src/lib/types.ts (named in its comment) and
// wire_test.go fails when their field names drift apart, so the two change
// together or not at all. Conversions from database rows live here too,
// next to the shape they produce.

import (
	"encoding/json"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// ---- jobs ----

// jobRow is Job.
type jobRow struct {
	ID           int64      `json:"id"`
	GithubJobID  int64      `json:"githubJobId"`
	Repo         string     `json:"repo"`
	RunID        int64      `json:"runId"`
	JobName      string     `json:"jobName"`
	Profile      string     `json:"profile"`
	State        string     `json:"state"`
	Note         string     `json:"note"`
	Backend      *string    `json:"backend"`
	RunnerName   string     `json:"runnerName"`
	Conclusion   string     `json:"conclusion"`
	CacheMode    string     `json:"cacheMode"`
	CacheHit     *bool      `json:"cacheHit"` // null: no cache mounted yet
	QueuedAt     *time.Time `json:"queuedAt"`
	StartedAt    *time.Time `json:"startedAt"`
	FinishedAt   *time.Time `json:"finishedAt"`
	HtmlUrl      string     `json:"htmlUrl"`
	HeadBranch   string     `json:"headBranch"`
	Event        string     `json:"event"`
	ForkFullName string     `json:"forkFullName"`
	RunnerLabel  string     `json:"runnerLabel"`
}

// jobStatsRow is JobStats.
type jobStatsRow struct {
	Queued    int64 `json:"queued"`
	Active    int64 `json:"active"`
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
}

// jobEventRow is JobEvent.
type jobEventRow struct {
	At    time.Time `json:"at"`
	State string    `json:"state"`
	Note  string    `json:"note"`
}

// instanceRow is Instance.
type instanceRow struct {
	ID          int64      `json:"id"`
	ExternalID  string     `json:"externalId"`
	State       string     `json:"state"`
	ExitCode    *int64     `json:"exitCode"`
	CreatedAt   time.Time  `json:"createdAt"`
	DestroyedAt *time.Time `json:"destroyedAt"`
}

// jobDetailRow is JobDetail (which extends Job).
type jobDetailRow struct {
	jobRow
	Labels    []string      `json:"labels"`
	BackendID *int64        `json:"backendId"`
	Attempts  int64         `json:"attempts"`
	Instance  *instanceRow  `json:"instance"`
	Events    []jobEventRow `json:"events"`
}

// intBoolPtr turns a nullable SQLite 0/1 into the wire's boolean | null.
func intBoolPtr(v *int64) *bool {
	if v == nil {
		return nil
	}
	b := *v != 0
	return &b
}

func toJobRow(j dbgen.Job, backendNames map[int64]string) jobRow {
	return toJobRowNamed(j, backendNames, nil)
}

func toJobRowNamed(j dbgen.Job, backendNames, providerNames map[int64]string) jobRow {
	var backend *string
	if j.BackendID != nil {
		if name, ok := backendNames[*j.BackendID]; ok {
			backend = &name
		}
	}
	if backend == nil && j.ProviderID != nil {
		if name, ok := providerNames[*j.ProviderID]; ok {
			backend = &name
		}
	}
	return jobRow{
		ID: j.ID, GithubJobID: j.GithubJobID, Repo: j.FullName, RunID: j.RunID,
		JobName: j.JobName, Profile: j.Profile, State: j.State, Note: j.Note,
		Backend: backend, RunnerName: j.RunnerName, Conclusion: j.Conclusion,
		CacheMode: j.CacheMode, CacheHit: intBoolPtr(j.CacheHit), QueuedAt: j.QueuedAt,
		StartedAt: j.StartedAt, FinishedAt: j.FinishedAt, HtmlUrl: j.HtmlUrl,
		HeadBranch: j.HeadBranch, Event: j.Event, ForkFullName: j.ForkFullName,
		RunnerLabel: j.RunnerLabel,
	}
}

func toJobDetail(j dbgen.Job, backendNames map[int64]string, inst *dbgen.Instance, events []dbgen.JobEvent) jobDetailRow {
	return toJobDetailNamed(j, backendNames, nil, inst, events)
}

func toJobDetailNamed(j dbgen.Job, backendNames, providerNames map[int64]string, inst *dbgen.Instance, events []dbgen.JobEvent) jobDetailRow {
	labels := []string{}
	_ = json.Unmarshal([]byte(j.Labels), &labels)
	evs := make([]jobEventRow, 0, len(events))
	for _, e := range events {
		evs = append(evs, jobEventRow{At: e.At, State: e.State, Note: e.Note})
	}
	var ir *instanceRow
	if inst != nil {
		ir = &instanceRow{
			ID: inst.ID, ExternalID: inst.ExternalID, State: inst.State,
			ExitCode: inst.ExitCode, CreatedAt: inst.CreatedAt, DestroyedAt: inst.DestroyedAt,
		}
	}
	return jobDetailRow{
		jobRow: toJobRowNamed(j, backendNames, providerNames), Labels: labels, BackendID: j.BackendID,
		Attempts: j.Attempts, Instance: ir, Events: evs,
	}
}

// ---- router ----

// routeRow is Route.
type routeRow struct {
	ID                  int64          `json:"id"`
	Position            int64          `json:"position"`
	MatchRepo           string         `json:"matchRepo"`
	MatchVisibility     string         `json:"matchVisibility"`
	MatchProfile        string         `json:"matchProfile"`
	Backends            []routeBackend `json:"backends"`
	OverflowWaitSeconds int64          `json:"overflowWaitSeconds"`
	Strategy            string         `json:"strategy"`
	Providers           []int64        `json:"providers"`
}

func toRouteRow(rt dbgen.Route) routeRow {
	return routeRow{
		ID: rt.ID, Position: rt.Position, MatchRepo: rt.MatchRepo,
		MatchVisibility: rt.MatchVisibility, MatchProfile: rt.MatchProfile,
		Backends: parseRouteBackends(rt.BackendsJson), OverflowWaitSeconds: rt.OverflowWaitSeconds,
		Strategy: rt.Strategy, Providers: parseProviderIDs(rt.ProvidersJson),
	}
}

// providerRow is Provider.
type providerRow struct {
	ID               int64             `json:"id"`
	Slug             string            `json:"slug"`
	Name             string            `json:"name"`
	Enabled          bool              `json:"enabled"`
	Labels           map[string]string `json:"labels"`
	MonthlyMinuteCap int64             `json:"monthlyMinuteCap"`
	MonthlyStartCap  int64             `json:"monthlyStartCap"`
	DailyStartCap    int64             `json:"dailyStartCap"`
	ConcurrencyLimit int64             `json:"concurrencyLimit"`
	Priority         int64             `json:"priority"`
	Weight           int64             `json:"weight"`
	UsageMinutes     int64             `json:"usageMinutes"`
	UsageStarts      int64             `json:"usageStarts"`
	UsageDayStarts   int64             `json:"usageDayStarts"`
	Preset           bool              `json:"preset"`
	InUse            int64             `json:"inUse"`
}

func toProviderRow(p dbgen.Provider, inUse int64) providerRow {
	return providerRow{
		ID: p.ID, Slug: p.Slug, Name: p.Name, Enabled: p.Enabled != 0,
		Labels: parseProviderLabels(p.LabelsJson), MonthlyMinuteCap: p.MonthlyMinuteCap,
		MonthlyStartCap: p.MonthlyStartCap, DailyStartCap: p.DailyStartCap,
		ConcurrencyLimit: p.ConcurrencyLimit, Priority: p.Priority, Weight: p.Weight,
		UsageMinutes: p.UsageMinutes, UsageStarts: p.UsageStarts, UsageDayStarts: p.UsageDayStarts,
		Preset: p.Preset != 0, InUse: inUse,
	}
}

// routerBackendRow is RouterBackend: the rule editor's backend picker.
type routerBackendRow struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Arch  string `json:"arch"`
	Slots int64  `json:"slots"`
}

// ---- backends ----

// agentRow is AgentInfo.
type agentRow struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	Slots      int64      `json:"slots"`
	InUse      int64      `json:"inUse"`
	Version    string     `json:"version"`
	VMTool     string     `json:"vmTool"`
}

type backendHealth struct {
	State string `json:"state"`
	Note  string `json:"note"`
}

// backendRow is Backend.
type backendRow struct {
	ID            int64         `json:"id"`
	Kind          string        `json:"kind"`
	Name          string        `json:"name"`
	Enabled       bool          `json:"enabled"`
	Slots         int64         `json:"slots"`
	Arch          string        `json:"arch"`
	Health        backendHealth `json:"health"`
	InUse         int64         `json:"inUse"`
	SpendCapCents int64         `json:"spendCapCents"`
	SpendCents    int64         `json:"spendCents"`
	Agents        []agentRow    `json:"agents"`
	HasToken      bool          `json:"hasToken"` // never the token itself
}

// toBackendRow: agents are the backend's own (agent backends only); inUse
// counts the backend's live instances.
func toBackendRow(b dbgen.Backend, inUse int64, agents []dbgen.Agent) backendRow {
	out := backendRow{
		ID: b.ID, Kind: b.Kind, Name: b.Name, Enabled: b.Enabled != 0,
		Slots: b.Slots, Arch: b.Arch,
		Health: backendHealth{State: b.HealthState, Note: b.HealthNote},
		InUse:  inUse, SpendCapCents: b.SpendCapCents, SpendCents: b.SpendCents,
		Agents:   []agentRow{},
		HasToken: b.SealedToken != nil && *b.SealedToken != "",
	}
	if b.Kind != "agent" {
		return out
	}
	for _, a := range agents {
		if a.BackendID != b.ID {
			continue
		}
		out.Agents = append(out.Agents, agentRow{
			ID: a.ID, Name: a.Name, Online: a.Online != 0, LastSeenAt: a.LastSeenAt,
			Slots: a.Slots, InUse: inUse, Version: a.Version, VMTool: a.VmTool,
		})
	}
	return out
}

// ---- cloud sessions ----

// sessionRow is CloudSession.
type sessionRow struct {
	ID         int64     `json:"id"`
	Repo       string    `json:"repo"`
	Branch     string    `json:"branch"`
	Host       string    `json:"host"`
	KeyName    string    `json:"keyName"`
	Online     bool      `json:"online"`
	Busy       bool      `json:"busy"`
	AttachedAt time.Time `json:"attachedAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

// sessionKeyRow is SessionKey. The key itself is only ever in the answer
// to its creation.
type sessionKeyRow struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Repos      []string   `json:"repos"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

func toSessionKeyRow(k dbgen.SessionKey, repoNames map[int64]string) sessionKeyRow {
	repos := []string{}
	for _, id := range keyRepoIDs(k) {
		if name, ok := repoNames[id]; ok {
			repos = append(repos, name)
		}
	}
	return sessionKeyRow{ID: k.ID, Name: k.Name, Repos: repos, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt}
}

// ---- profiles ----

// profileRow is Profile.
type profileRow struct {
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Arch          string     `json:"arch"`
	CPU           int64      `json:"cpu"`
	MemoryMb      int64      `json:"memoryMb"`
	DiskGb        int64      `json:"diskGb"`
	MaxJobMinutes int64      `json:"maxJobMinutes"`
	Image         string     `json:"image"`
	RunnerVersion string     `json:"runnerVersion"`
	BuiltAt       *time.Time `json:"builtAt"`
}

func toProfileRow(p dbgen.Profile) profileRow {
	return profileRow{
		Name: p.Name, Description: p.Description, Arch: p.Arch, CPU: p.Cpu,
		MemoryMb: p.MemoryMb, DiskGb: p.DiskGb, MaxJobMinutes: p.MaxJobMinutes,
		Image: p.Image, RunnerVersion: p.RunnerVersion, BuiltAt: p.BuiltAt,
	}
}

// ---- caches ----

// cacheRow is CacheRow.
type cacheRow struct {
	RepoID      int64      `json:"repoId"`
	Repo        string     `json:"repo"`
	BackendID   int64      `json:"backendId"`
	Backend     string     `json:"backend"`
	Location    string     `json:"location"`
	SizeBytes   int64      `json:"sizeBytes"`
	Hits        int64      `json:"hits"`
	Misses      int64      `json:"misses"`
	LastWriteAt *time.Time `json:"lastWriteAt"`
	LastUseAt   *time.Time `json:"lastUseAt"`
}

func toCacheRow(c dbgen.ListCachesRow, backendNames map[int64]string) cacheRow {
	return cacheRow{
		RepoID: c.RepoID, Repo: c.FullName, BackendID: c.BackendID,
		Backend: backendNames[c.BackendID], Location: c.Location,
		SizeBytes: c.SizeBytes, Hits: c.Hits, Misses: c.Misses,
		LastWriteAt: c.LastWriteAt, LastUseAt: c.LastUseAt,
	}
}

// ---- repositories ----

// repoRow is RepoRow.
type repoRow struct {
	ID                 int64    `json:"id"`
	FullName           string   `json:"fullName"`
	Visibility         string   `json:"visibility"`
	ForkPolicy         string   `json:"forkPolicy"`
	AllowHost          bool     `json:"allowHost"`
	AllowSSHGift       bool     `json:"allowSshgift"`
	AllowSessions      bool     `json:"allowSessions"`
	CacheWriteBranches []string `json:"cacheWriteBranches"`
	AllowedProfiles    []string `json:"allowedProfiles"`
	ConcurrencyLimit   int64    `json:"concurrencyLimit"`
	DefaultBranch      string   `json:"defaultBranch"`
	// ForkSeenAt: when the first fork PR job was seen; with a fork policy
	// other than "allow", the repo is then kept off hosts (forkLocked).
	ForkSeenAt *time.Time `json:"forkSeenAt"`
	// HostRouteWarning: set when the repo may run on the Mac (host switch
	// on, not fork-locked) but no routing rule would ever send it there.
	HostRouteWarning string    `json:"hostRouteWarning"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

func toRepoRow(rp dbgen.Repo) repoRow {
	branches, profiles := []string{}, []string{}
	_ = json.Unmarshal([]byte(rp.CacheWriteBranches), &branches)
	_ = json.Unmarshal([]byte(rp.AllowedProfiles), &profiles)
	if branches == nil {
		branches = []string{}
	}
	if profiles == nil {
		profiles = []string{}
	}
	return repoRow{
		ID: rp.ID, FullName: rp.FullName, Visibility: rp.Visibility,
		ForkPolicy: rp.ForkPolicy, AllowHost: rp.AllowHost != 0,
		AllowSSHGift:       rp.AllowSshgift != 0 && rp.Visibility == "public",
		AllowSessions:      rp.AllowSessions != 0,
		CacheWriteBranches: branches, AllowedProfiles: profiles,
		ConcurrencyLimit: rp.ConcurrencyLimit, DefaultBranch: rp.DefaultBranch,
		ForkSeenAt: rp.ForkSeenAt, UpdatedAt: rp.UpdatedAt,
	}
}

// ---- github app ----

// githubStatusRow is GithubStatus.
type githubStatusRow struct {
	Connected  bool   `json:"connected"`
	AppID      *int64 `json:"appId"`
	Slug       string `json:"slug"`
	InstallURL string `json:"installUrl"`
	// BaseURLOk is false when the public base URL cannot work for a GitHub
	// App (BaseURLProblem says why); always true in demo mode.
	BaseURLOk      bool   `json:"baseUrlOk"`
	BaseURLProblem string `json:"baseUrlProblem,omitempty"`
}
