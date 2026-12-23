package restic

import (
	"path/filepath"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
)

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
