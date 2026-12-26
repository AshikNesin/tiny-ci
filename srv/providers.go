package srv

// External drop-in GitHub Actions providers. tiny-ci never provisions them:
// the relay returns the provider's runs-on label and the provider's own
// GitHub App runs the job. Usage is counted from workflow_job webhooks.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// providerPreset is one verified free-tier drop-in from awesome-free-ci.
// Seeded disabled until the user turns it on.
type providerPreset struct {
	Slug, Name                           string
	Labels                               map[string]string
	MonthlyMinuteCap, MonthlyStartCap    int64
	DailyStartCap, Concurrency, Priority int64
}

// Label keys are "os/arch/cpus". A missing size falls back to the nearest
// smaller size, then to "os/arch".
var providerPresets = []providerPreset{
	{
		Slug: "github", Name: "GitHub Actions",
		MonthlyMinuteCap: 2000, Concurrency: 20, Priority: 80,
		Labels: map[string]string{
			"linux/x64/2": "ubuntu-latest", "linux/arm64/2": "ubuntu-24.04-arm",
			"windows/x64/2": "windows-latest", "macos/arm64/2": "macos-latest",
		},
	},
	{
		Slug: "groundbox", Name: "Groundbox",
		MonthlyMinuteCap: 3000, Concurrency: 20, Priority: 10,
		Labels: map[string]string{
			"linux/x64/2": "groundbox-2vcpu", "linux/x64/4": "groundbox-4vcpu",
			"linux/arm64/2": "groundbox-arm64-2vcpu",
			"windows/x64/2": "groundbox-windows-2vcpu",
			"macos/arm64/2": "groundbox-macos",
		},
	},
	{
		Slug: "runloft", Name: "Runloft",
		MonthlyMinuteCap: 3000, Concurrency: 8, Priority: 20,
		Labels: map[string]string{
			"linux/x64/2": "runloft-ubuntu-24.04", "linux/x64/4": "runloft-ubuntu-24.04-4cpu",
		},
	},
	{
		Slug: "checklane", Name: "Checklane",
		MonthlyMinuteCap: 3000, Concurrency: 16, Priority: 30,
		Labels: map[string]string{
			"linux/x64/2": "checklane-2vcpu", "linux/x64/4": "checklane-4vcpu",
		},
	},
	{
		Slug: "avrea", Name: "Avrea",
		MonthlyMinuteCap: 3000, Concurrency: 32, Priority: 40,
		Labels: map[string]string{
			"linux/x64/2": "avrea-ubuntu-24.04-2-vcpu", "linux/x64/4": "avrea-ubuntu-24.04-4-vcpu",
			"linux/arm64/2": "avrea-ubuntu-24.04-arm-2-vcpu",
			"windows/x64/2": "avrea-windows-2022-2-vcpu",
			"macos/arm64/2": "avrea-macos-14-2-vcpu",
		},
	},
	{
		Slug: "instabox", Name: "InstaBox CI",
		DailyStartCap: 100, Concurrency: 1, Priority: 50,
		Labels: map[string]string{"linux/x64/4": "instabox-medium"},
	},
	{
		Slug: "ubicloud", Name: "Ubicloud",
		MonthlyMinuteCap: 1250, Concurrency: 10, Priority: 60,
		Labels: map[string]string{
			"linux/x64/2": "ubicloud-standard-2", "linux/arm64/2": "ubicloud-standard-2-arm",
		},
	},
	{
		Slug: "codebuild", Name: "AWS CodeBuild",
		MonthlyMinuteCap: 100, Concurrency: 5, Priority: 70,
		Labels: map[string]string{
			"linux/x64/2": "codebuild-tiny-ci", "linux/arm64/2": "codebuild-tiny-ci-arm",
		},
	},
}

func (s *Server) seedProviderPresets() error {
	q := dbgen.New(s.DB)
	ctx := context.Background()
	n, err := q.CountProviders(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for _, p := range providerPresets {
		labels, _ := json.Marshal(p.Labels)
		if _, err := q.InsertProvider(ctx, dbgen.InsertProviderParams{
			Slug: p.Slug, Name: p.Name, Enabled: 0, LabelsJson: string(labels),
			MonthlyMinuteCap: p.MonthlyMinuteCap, MonthlyStartCap: p.MonthlyStartCap,
			DailyStartCap: p.DailyStartCap, ConcurrencyLimit: p.Concurrency,
			Priority: p.Priority, Weight: 1, Preset: 1,
		}); err != nil {
			return err
		}
	}
	return nil
}

func parseProviderLabels(raw string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// providerLabel picks the runs-on label for os/arch/cpus. Empty = cannot run.
func providerLabel(p dbgen.Provider, osName, arch string, cpus int) string {
	labels := parseProviderLabels(p.LabelsJson)
	osName = normOS(osName)
	arch = normArch(arch)
	if cpus <= 0 {
		cpus = 2
	}
	// Exact size, then the next larger size we know, then any size.
	for _, size := range []int{cpus, 2, 4, 8, 16, 1} {
		if size < cpus && size != cpus {
			continue
		}
		if l := labels[osName+"/"+arch+"/"+strconv.Itoa(size)]; l != "" {
			return l
		}
	}
	if l := labels[osName+"/"+arch]; l != "" {
		return l
	}
	// A provider that only lists a default Linux x64 label can take either-arch jobs.
	if osName == "linux" && (arch == "x64" || arch == "amd64" || arch == "either") {
		if l := labels["linux/x64/2"]; l != "" {
			return l
		}
		if l := labels["linux/x64"]; l != "" {
			return l
		}
	}
	return ""
}

func providerFits(p dbgen.Provider, osName, arch string, cpus int) bool {
	return providerLabel(p, osName, arch, cpus) != ""
}

func normOS(s string) string {
	switch strings.ToLower(s) {
	case "macos", "darwin", "osx":
		return "macos"
	case "windows", "win":
		return "windows"
	default:
		return "linux"
	}
}

func normArch(s string) string {
	switch strings.ToLower(s) {
	case "arm64", "aarch64", "arm":
		return "arm64"
	case "either", "":
		return "either"
	default:
		return "x64"
	}
}

func utcMonth(t time.Time) string { return t.UTC().Format("2006-01") }
func utcDay(t time.Time) string   { return t.UTC().Format("2006-01-02") }

// providerUsage returns this UTC month's minutes and starts, resetting
// the stored counters when the month or day has rolled.
func (s *Server) providerUsage(ctx context.Context, p dbgen.Provider, now time.Time) (minutes, starts, dayStarts int64) {
	month, day := utcMonth(now), utcDay(now)
	q := dbgen.New(s.DB)
	if p.UsageMonth != month {
		_ = q.ResetProviderUsage(ctx, dbgen.ResetProviderUsageParams{
			UsageMonth: month, UsageDay: day, ID: p.ID,
		})
		return 0, 0, 0
	}
	minutes, starts = p.UsageMinutes, p.UsageStarts
	if p.UsageDay != day {
		_ = q.SetProviderDay(ctx, dbgen.SetProviderDayParams{UsageDay: day, ID: p.ID})
		return minutes, starts, 0
	}
	return minutes, starts, p.UsageDayStarts
}

func providerCapped(p dbgen.Provider, minutes, starts, dayStarts int64) string {
	if p.MonthlyMinuteCap > 0 && minutes >= p.MonthlyMinuteCap {
		return p.Name + " hit its monthly minute cap"
	}
	if p.MonthlyStartCap > 0 && starts >= p.MonthlyStartCap {
		return p.Name + " hit its monthly start cap"
	}
	if p.DailyStartCap > 0 && dayStarts >= p.DailyStartCap {
		return p.Name + " hit its daily start cap"
	}
	return ""
}

func (s *Server) addProviderUsage(ctx context.Context, id int64, minutes, starts int64) {
	q := dbgen.New(s.DB)
	p, err := q.GetProvider(ctx, id)
	if err != nil {
		return
	}
	now := time.Now()
	month, day := utcMonth(now), utcDay(now)
	if p.UsageMonth != month {
		_ = q.ResetProviderUsage(ctx, dbgen.ResetProviderUsageParams{UsageMonth: month, UsageDay: day, ID: id})
	} else if p.UsageDay != day {
		_ = q.SetProviderDay(ctx, dbgen.SetProviderDayParams{UsageDay: day, ID: id})
	}
	_ = q.AddProviderUsage(ctx, dbgen.AddProviderUsageParams{
		UsageMonth: month, UsageMinutes: minutes, UsageStarts: starts,
		UsageDay: day, UsageDayStarts: starts, ID: id,
	})
}

// billedMinutes is GitHub-style: each started minute counts, minimum 1.
func billedMinutes(start, end time.Time) int64 {
	if start.IsZero() || end.Before(start) {
		return 1
	}
	secs := end.Sub(start).Seconds()
	m := int64(secs / 60)
	if secs > float64(m*60) || m == 0 {
		m++
	}
	return m
}

func providerByLabel(providers []dbgen.Provider, labels []string) *dbgen.Provider {
	want := map[string]bool{}
	for _, l := range labels {
		want[l] = true
	}
	for i := range providers {
		for _, label := range parseProviderLabels(providers[i].LabelsJson) {
			if want[label] {
				return &providers[i]
			}
		}
	}
	return nil
}

func slugify(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	dash := false
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
			dash = false
			continue
		}
		if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fmt.Sprintf("provider-%d", time.Now().Unix()%100000)
	}
	return out
}
