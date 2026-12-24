package restic

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// TestPatternLine: restic trims the lines of a pattern file, skips comments
// and expands variables, so what those would change is written another way.
func TestPatternLine(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"*.tmp":            "*.tmp",
		"!/srv/keep me/**": "!/srv/keep me/**",
		" lead":            "[ ]lead",
		"trail ":           "trail[ ]",
		"  ":               "[ ][ ]",
		" ":                "[ ]",
		"\u00a0nbsp\u00a0": "[\u00a0]nbsp[\u00a0]",
		"#hash":            "[#]hash",
		"!#hash":           "!#hash",
		"a#b":              "a#b",
		"$HOME/${x}/$$":    "$$HOME/$${x}/$$$$",
		`esc\ `:            "esc[ ]",
		`esc\\ `:           `esc\\[ ]`,
		"a[ b] ":           "a[ b][ ]",
	} {
		if got := patternLine(in, "linux"); got != want {
			t.Errorf("patternLine(%q) = %q, want %q", in, got, want)
		}
	}
	// A backslash separates names there.
	if got, want := patternLine(`C:\dir\ `, "windows"), `C:\dir\[ ]`; got != want {
		t.Errorf("on Windows: %q, want %q", got, want)
	}
}

// TestPatternFiles: all patterns of a command are in one file, in order; a
// line break is refused, since it would end a pattern early.
func TestPatternFiles(t *testing.T) {
	t.Parallel()
	e := &engine{goos: "linux"}
	dir := t.TempDir()
	flags, err := e.patternFiles(dir, command{excludes: []string{"*.log", "!keep.log", "/srv/own"}})
	if err != nil || len(flags) != 1 || flags[0] != "--exclude-file="+filepath.Join(dir, "excludes.txt") {
		t.Fatalf("flags %q, %v", flags, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "excludes.txt"))
	if want := "# Written by Syncr\n*.log\n!keep.log\n/srv/own\n"; err != nil || string(data) != want {
		t.Errorf("file %q, %v; want %q", data, err, want)
	}
	if flags, err := e.patternFiles(dir, command{}); err != nil || len(flags) != 0 {
		t.Errorf("no patterns: %q, %v", flags, err)
	}
	for _, p := range []string{"/srv/a\nb", "/srv/a\r"} {
		if _, err := e.patternFiles(dir, command{includes: []string{p}}); runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED {
			t.Errorf("%q: %v", p, err)
		}
	}
}

// TestBrokenPatternsAreRefused: a pattern that restic's own check lets pass,
// but that fails for some names, would keep every other pattern from them,
// also those that keep restic out of the worker's own folders. Such a job
// never starts restic.
func TestBrokenPatternsAreRefused(t *testing.T) {
	t.Parallel()
	broken := []string{"[w]*[", "[", "a/[b/c]", "[]", "[a-]", "[^]", "!x*[a"}
	valid := []string{"*.tmp", "[*]", "[*-z]a", "[^a]", "[[]x]", "a/../b", "!", "**/x/**", "]"}
	if filepath.Separator == '/' { // a separator on Windows
		broken, valid = append(broken, `end\`), append(valid, `\[`)
	}
	for _, p := range broken {
		te := newTestEnv(t)
		_, _, err := te.run(backupSpec(remoteRepo(), &syncrv1.ResticBackup{Paths: []string{te.local("docs")}, Excludes: []string{"*.tmp", p}}))
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC)
		if !strings.Contains(err.Error(), "is not valid") || te.sup.called > 0 {
			t.Errorf("%q: %v (restic ran %d times)", p, err, te.sup.called)
		}
	}
	for _, p := range valid {
		if !validPattern(p) {
			t.Errorf("%q is refused", p)
		}
	}
}
