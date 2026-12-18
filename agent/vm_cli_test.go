package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ci/backend"
)

func TestOutputTailKeepsTheLastLines(t *testing.T) {
	tail := &outputTail{}
	for _, chunk := range []string{"√ Connected to Git", "Hub\r\n\n", "line 2\nline 3\nline 4\n", "An error occurred: ", "Runner version v2.300.0 is deprecated"} {
		_, _ = tail.Write([]byte(chunk))
	}
	got := tail.String()
	want := "line 2 | line 3 | line 4 | An error occurred: Runner version v2.300.0 is deprecated"
	if got != want {
		t.Fatalf("tail = %q\nwant %q", got, want)
	}
	_, _ = tail.Write([]byte(strings.Repeat("x", 2*tailChars) + "\n"))
	if got := tail.String(); len(got) > tailChars+len("…") || !strings.HasSuffix(got, "xxx") {
		t.Fatalf("long tail not trimmed from the front: %d chars", len(got))
	}
}

// launchd gives the agent PATH=/usr/bin:/bin:/usr/sbin:/sbin; docker's
// credential helper lives beside docker, so that directory must be on the
// tool's PATH.
func TestToolEnvPutsTheToolDirOnPath(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	var path string
	n := 0
	for _, kv := range toolEnv("/Applications/OrbStack.app/Contents/MacOS/xbin/docker") {
		if strings.HasPrefix(kv, "PATH=") {
			path, n = strings.TrimPrefix(kv, "PATH="), n+1
		}
	}
	if n != 1 {
		t.Fatalf("want exactly one PATH, got %d", n)
	}
	if !strings.HasPrefix(path, "/Applications/OrbStack.app/Contents/MacOS/xbin:/usr/local/bin:") ||
		!strings.HasSuffix(path, ":/usr/bin:/bin:/usr/sbin:/sbin") {
		t.Fatalf("PATH = %q", path)
	}
}

// An image with no runner says so, and that line becomes the exit reason.
func TestRunnerCommandExplainsAMissingRunner(t *testing.T) {
	for _, d := range runnerDirs {
		if _, err := os.Stat(filepath.Join(d, "run.sh")); err == nil {
			t.Skipf("%s exists on this machine", d)
		}
	}
	m := newCLIManager(cliTool{
		name: "test", bin: "/bin/sh",
		runArgs: func(backend.Spec, string, string) ([]string, []string) {
			return runnerCommand[1:], nil // drop "/bin/sh": it is the tool
		},
		list:   func(context.Context) ([]string, error) { return nil, nil },
		rmArgs: func(string) []string { return []string{"-c", "true"} },
	})
	if err := m.Create(t.Context(), backend.Spec{Name: "tci-2", JITConfig: "jit-2"}); err != nil {
		t.Fatal(err)
	}
	st, err := m.Wait(t.Context(), "tci-2")
	if err != nil || st.Code != 127 || !strings.Contains(st.Err, "no actions/runner (run.sh) in this image") {
		t.Fatalf("exit = %+v, %v", st, err)
	}
	if strings.Contains(st.Err, "jit-2") {
		t.Fatal("JIT config leaked into the exit reason")
	}
}

// A missing image is pulled before the VM starts, and a pull that fails
// fails Create with the tool's own words, not a runner that "came online".
// An image with no native variant runs as the other arch when the profile
// takes either.
func TestCreatePullsAMissingImageAndReportsFailure(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool")
	other := otherPlatform()
	// State: a file per pulled image@platform. inspect prints the platform
	// of a pulled image. "foreign/*" exists only as the other platform.
	script := `#!/bin/sh
d="` + dir + `"
key() { echo "$1" | tr '/:' '__'; }
case "$1" in
inspect) for f in "$d"/pulled-$(key "$2")-*; do [ -e "$f" ] && cat "$f" && exit 0; done; exit 1 ;;
pull) img="$2"; plat=""
      if [ "$2" = --platform ]; then plat="$3"; img="$4"; fi
      case "$img" in
      good/*) echo "${plat:-linux/native}" >"$d/pulled-$(key "$img")-x"; exit 0 ;;
      foreign/*) if [ "$plat" = "` + other + `" ]; then echo "$plat" >"$d/pulled-$(key "$img")-x"; exit 0; fi
                 echo "no matching manifest for linux/native in the manifest list entries" >&2; exit 1 ;;
      esac
      echo "Unable to find image '$img' locally"; echo "denied: requested access to the resource is denied" >&2; exit 1 ;;
run) echo "runner up as ${2:-default}"; echo "$3" >"$d/ran"; exit 0 ;;
esac`
	if err := os.WriteFile(tool, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := newCLIManager(cliTool{
		name: "test", bin: tool,
		runArgs: func(spec backend.Spec, _, platform string) ([]string, []string) {
			return []string{"run", platform, spec.Image}, nil
		},
		list:        func(context.Context) ([]string, error) { return nil, nil },
		rmArgs:      func(string) []string { return []string{"rm"} },
		inspectArgs: func(image string) []string { return []string{"inspect", image} },
		pullArgs: func(image, platform string) []string {
			if platform != "" {
				return []string{"pull", "--platform", platform, image}
			}
			return []string{"pull", image}
		},
	})
	run := func(name, image string, arch ...string) backend.ExitStatus {
		t.Helper()
		spec := backend.Spec{Name: name, JITConfig: "j", Image: image}
		if len(arch) > 0 {
			spec.Arch = arch[0]
		}
		if err := m.Create(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		st, err := m.Wait(t.Context(), name)
		if err != nil || st.Code != 0 {
			t.Fatalf("exit = %+v, %v", st, err)
		}
		return st
	}

	err := m.Create(t.Context(), backend.Spec{Name: "tci-3", JITConfig: "j", Image: "bad/img"})
	if err == nil || !strings.Contains(err.Error(), "could not pull image bad/img") ||
		!strings.Contains(err.Error(), "denied: requested access to the resource is denied") {
		t.Fatalf("Create error = %v", err)
	}
	if st := run("tci-4", "good/img"); st.Err != "runner up as default" {
		t.Fatalf("good/img ran as %q", st.Err)
	}
	if st := run("tci-5", "foreign/img"); st.Err != "runner up as "+other {
		t.Fatalf("foreign/img should run emulated as %s: %q", other, st.Err)
	}
	// Now present: no second pull, same platform.
	if st := run("tci-6", "foreign/img"); st.Err != "runner up as "+other {
		t.Fatalf("cached foreign/img ran as %q", st.Err)
	}

	ran := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "ran"))
		return strings.TrimSpace(string(b))
	}
	otherArch, native := strings.TrimPrefix(other, "linux/"), runtime.GOARCH
	// A tag naming the other arch runs its native sibling when the
	// profile takes either arch…
	run("tci-7", "good/img:linux-"+otherArch+"-v2", "either")
	if got := ran(); got != "good/img:linux-"+native+"-v2" {
		t.Fatalf("either profile ran %q, want the native tag", got)
	}
	// …but as named when the profile asks for that arch…
	run("tci-8", "good/img:linux-"+otherArch, otherArch)
	if got := ran(); got != "good/img:linux-"+otherArch {
		t.Fatalf("%s profile ran %q", otherArch, got)
	}
	// …and as named, emulated, when there is no native tag.
	if st := run("tci-9", "foreign/img:linux-"+otherArch, "either"); st.Err != "runner up as "+other ||
		ran() != "foreign/img:linux-"+otherArch {
		t.Fatalf("no native tag: ran %q as %q", ran(), st.Err)
	}
}

func TestNativeSibling(t *testing.T) {
	other, native := strings.TrimPrefix(otherPlatform(), "linux/"), runtime.GOARCH
	for _, c := range []struct{ image, arch, want string }{
		{"ghcr.io/o/tinyci-runner:linux-" + other, "either", "ghcr.io/o/tinyci-runner:linux-" + native},
		{"ghcr.io/o/tinyci-runner:linux-" + other + "-v2.339.1", "", "ghcr.io/o/tinyci-runner:linux-" + native + "-v2.339.1"},
		{"ghcr.io/o/tinyci-runner:linux-" + other, other, ""},
		{"ghcr.io/o/tinyci-runner:linux-" + other, native, ""},
		{"ghcr.io/o/tinyci-runner:linux", "either", ""},
		{"ghcr.io/o/tinyci-runner:" + other + "ish", "either", ""},
		{"localhost:5000/" + other + "-img", "either", ""},
		{"ghcr.io/o/img@sha256:" + other, "either", ""},
	} {
		if got := nativeSibling(c.image, c.arch); got != c.want {
			t.Errorf("nativeSibling(%q, %q) = %q, want %q", c.image, c.arch, got, c.want)
		}
	}
}
