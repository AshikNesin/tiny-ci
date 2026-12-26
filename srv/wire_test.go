package srv

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// wireTwins maps each interface in web/src/lib/types.ts that the server
// sends to its Go struct in wire.go. A new payload interface needs a line
// here (the test fails until it has one).
var wireTwins = map[string]any{
	"Job":           jobRow{},
	"JobStats":      jobStatsRow{},
	"JobEvent":      jobEventRow{},
	"Instance":      instanceRow{},
	"JobDetail":     jobDetailRow{},
	"RouteBackend":  routeBackend{},
	"Route":         routeRow{},
	"RouterBackend": routerBackendRow{},
	"AgentInfo":     agentRow{},
	"Backend":       backendRow{},
	"CloudSession":  sessionRow{},
	"SessionKey":    sessionKeyRow{},
	"Profile":       profileRow{},
	"CacheRow":      cacheRow{},
	"RepoRow":       repoRow{},
	"GithubStatus":  githubStatusRow{},
	"Provider":      providerRow{},
}

// Request bodies the UI sends; the handlers decode them (not checked here).
var wireInputs = []string{"RouteInput", "BackendInput", "ProfileInput", "RepoInput", "SessionKeyInput", "ProviderInput"}

// tsInterfaces reads `export interface X [extends Y] { field: ... }` blocks
// (top-level fields only) from types.ts, with inherited fields resolved.
func tsInterfaces(t *testing.T, src string) map[string][]string {
	t.Helper()
	head := regexp.MustCompile(`(?m)^export interface (\w+)(?: extends (\w+))? \{\n((?:.*\n)*?)\}`)
	field := regexp.MustCompile(`(?m)^  (\w+)\??:`)
	own, parent := map[string][]string{}, map[string]string{}
	for _, m := range head.FindAllStringSubmatch(src, -1) {
		for _, f := range field.FindAllStringSubmatch(m[3], -1) {
			own[m[1]] = append(own[m[1]], f[1])
		}
		parent[m[1]] = m[2]
	}
	out := map[string][]string{}
	for name := range own {
		var all []string
		for n := name; n != ""; n = parent[n] {
			all = append(all, own[n]...)
		}
		slices.Sort(all)
		out[name] = all
	}
	return out
}

// jsonFields lists a struct's JSON field names, flattening embedded structs.
func jsonFields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

// types.ts is the wire contract: every payload interface has a Go twin
// with exactly its field names.
func TestWireContract(t *testing.T) {
	raw, err := os.ReadFile("../web/src/lib/types.ts")
	if err != nil {
		t.Fatal(err)
	}
	ts := tsInterfaces(t, string(raw))
	if len(ts) < len(wireTwins) {
		t.Fatalf("parsed only %d interfaces from types.ts; the parser is out of date", len(ts))
	}
	for name, fields := range ts {
		if slices.Contains(wireInputs, name) {
			continue
		}
		twin, ok := wireTwins[name]
		if !ok {
			t.Errorf("types.ts interface %s has no Go twin in wireTwins", name)
			continue
		}
		goFields := jsonFields(reflect.TypeOf(twin))
		slices.Sort(goFields)
		if !slices.Equal(fields, goFields) {
			t.Errorf("%s drifted:\n  types.ts: %v\n  Go:       %v", name, fields, goFields)
		}
	}
	for name := range wireTwins {
		if _, ok := ts[name]; !ok {
			t.Errorf("wireTwins names %s, which types.ts does not declare", name)
		}
	}
}
