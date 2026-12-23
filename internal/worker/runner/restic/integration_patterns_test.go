//go:build integration

package restic

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
)

// oddNames are file names that mean something else to restic as a line of a
// pattern file, or as a pattern, each with the file that would be matched
// in its place.
func oddNames() map[string]string {
	names := map[string]string{
		" lead":        "lead",
		"\u00a0nbsp":   "nbsp",
		"#hash":        "hash",
		"$HOME":        "HOME",
		"${x}y":        "y",
		"cost$":        "cost",
		"$$":           "$",
		"!bang":        "bang",
		"br[ack]et":    "bracket",
		"überñ 日本.txt": "ubern.txt",
	}
	if runtime.GOOS != "windows" { // not file names there
		maps.Copy(names, map[string]string{
			"trail ":        "trail",
			" ":             "x",
			"st*r":          "star",
			"wh?t":          "what",
			`back\slash`:    "backslash",
			`end\`:          "end",
			`esc\ `:         "esc",
			"#$ \\*[a]? é ": "#$ \\*[a]? é",
		})
	}
	return names
}

// TestIntegrationPatternFiles runs backups and restores with as many
// patterns as the API allows, long ones, more than fits a command line (on
// Linux too), around patterns for odd file names: restic must match exactly
// the files they name. The patterns that keep restic out of the worker's
// own files must still win over the user's.
func TestIntegrationPatternFiles(t *testing.T) {
	var secret string
	h := newHarnessWith(t, func(h *harness, cfg *Config) {
		secret = h.local("own", "$secret #1 ")
		if runtime.GOOS == "windows" {
			secret = h.local("beside", "secret")
		}
		cfg.Reserved = []string{secret}
	})
	src := h.local("own", "src")
	odd := oddNames()
	all := map[string]bool{}
	for name, decoy := range odd {
		all[name], all[decoy] = true, true
	}
	for name := range all {
		writeFile(t, filepath.Join(src, name), []byte(name))
	}
	writeFile(t, secret, []byte("the worker's"))
	decoys := maps.Clone(all)
	for name := range odd {
		delete(decoys, name)
	}

	filler := strings.Repeat("x", 3000)
	fill := func(first string, pats []string) []string {
		out := make([]string, 0, 1000)
		for i := range 1000 - len(pats) {
			out = append(out, first+filler+strconv.Itoa(i))
		}
		return append(out, pats...)
	}
	literal := func(dir string, names map[string]string) []string {
		var out []string
		for name := range names {
			out = append(out, includePattern(dir+"/"+name, runtime.GOOS))
		}
		return out
	}
	check := func(what, dir string, want map[string]bool) {
		t.Helper()
		got := map[string]bool{}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			got[filepath.Base(path)] = true
			return nil
		})
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", what, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		}
	}
	h.init(itPassword)
	backup := func(excludes ...string) string {
		t.Helper()
		res, _ := h.backup(&syncrv1.ResticBackup{Paths: []string{h.local("own")}, Excludes: excludes})
		return res.Output.GetResticBackup().GetSnapshotId()
	}
	tree := filepath.ToSlash(src)
	if vol := filepath.VolumeName(src); vol != "" {
		tree = "/" + strings.TrimSuffix(vol, ":") + filepath.ToSlash(src[len(vol):])
	}
	n := 0
	restore := func(op *syncrv1.ResticRestore) string {
		t.Helper()
		n++
		op.Target = h.local("restore" + strconv.Itoa(n))
		if err := os.MkdirAll(op.Target, 0o755); err != nil {
			t.Fatal(err)
		}
		h.mustRun(func(s *syncrv1.JobSpec) {
			op.Repository = h.repo(itPassword)
			s.Operation = &syncrv1.JobSpec_ResticRestore{ResticRestore: op}
		})
		return op.Target
	}

	// Everything, but for the worker's own file: no pattern takes that back.
	full := backup("!**", "!"+includePattern(filepath.ToSlash(secret), runtime.GOOS))
	check("a backup", restore(&syncrv1.ResticRestore{SnapshotId: full}), all)

	// Without the odd names, all but one, which a last pattern takes back.
	want := maps.Clone(decoys)
	want["#hash"] = true
	some := backup(append(fill("/", literal(filepath.ToSlash(src), odd))[1:], "!#hash")...)
	check("a backup with excludes", restore(&syncrv1.ResticRestore{SnapshotId: some}), want)

	// Selected items.
	paths := fill(tree+"/", nil)[len(odd):]
	want = map[string]bool{}
	for name := range odd {
		paths, want[name] = append(paths, tree+"/"+name), true
	}
	check("a restore of selected items", restore(&syncrv1.ResticRestore{SnapshotId: full, Paths: paths}), want)

	// Exclude patterns.
	check("a restore with excludes", restore(&syncrv1.ResticRestore{SnapshotId: full, Subfolder: tree, Excludes: fill("/", literal("", odd))}), decoys)

	// Include patterns as a user writes them.
	includes, want := []string{" lead", "#hash", "$HOME", "b*g", "!bang"}, map[string]bool{"#hash": true, "$HOME": true}
	want[" lead"] = true
	if runtime.GOOS != "windows" {
		includes = append(includes, "trail ", `esc\\\ `)
		want["trail "], want[`esc\ `] = true, true
	}
	check("a restore with includes", restore(&syncrv1.ResticRestore{SnapshotId: full, Includes: includes}), want)
}
