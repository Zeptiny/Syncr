//go:build integration

package restic

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
)

// TestIntegrationBackupOfAnEmptyFolder: when a drive is not mounted, its
// empty mount point is backed up instead. Those runs make no snapshots, so
// retention keeps the real one; with an exclude pattern that leaves out
// every file, or when the job allows it, the snapshot is made.
func TestIntegrationBackupOfAnEmptyFolder(t *testing.T) {
	h := newHarnessWith(t, func(h *harness, cfg *Config) {
		policy, err := localfs.NewPolicy([]string{h.root})
		if err != nil {
			t.Fatal(err)
		}
		cfg.Paths = policy
	})
	drive := h.local("drive")
	mount := func(files ...string) {
		t.Helper()
		if err := removeContents(drive); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			writeFile(t, filepath.Join(drive, f), []byte("precious\n"))
		}
	}
	h.init(itPassword)
	backup := func(b *syncrv1.ResticBackup) ([]string, error) {
		b.Repository, b.Paths = h.repo(itPassword), []string{drive}
		res, _, err := h.run(t.Context(), func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: b}
		})
		return res.Warnings, err
	}
	mount("photos/a.jpg")
	if warnings, err := backup(&syncrv1.ResticBackup{}); err != nil || len(warnings) != 0 {
		t.Fatalf("backup = %q, %v", warnings, err)
	}
	mount() // the drive is gone
	for range 3 {
		_, err := backup(&syncrv1.ResticBackup{})
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY)
	}
	// Another drive took its mount point along: that is no file either.
	_, _, err := h.run(t.Context(), func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{
			Repository: h.repo(itPassword), Paths: []string{drive, h.local("gone")},
		}}
	})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY)
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
			Repository: h.repo(itPassword), Policy: &syncrv1.ResticRetentionPolicy{KeepLast: 3}, Prune: true,
		}}
	})
	if got := h.snapshots(&syncrv1.ResticSnapshots{}); len(got) != 1 || got[0].GetSummary().GetTotalFilesProcessed() != 1 {
		t.Fatalf("snapshots after retention = %v, want the real one alone", got)
	}

	if warnings, err := backup(&syncrv1.ResticBackup{AllowEmpty: true}); err != nil || len(warnings) != 0 {
		t.Errorf("allowed = %q, %v; want a snapshot without a warning", warnings, err)
	}
	mount("photos/a.jpg")
	warnings, err := backup(&syncrv1.ResticBackup{Excludes: []string{"*.jpg"}})
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "no file was saved") {
		t.Errorf("every file excluded = %q, %v; want a warning", warnings, err)
	}
	if got := h.snapshots(&syncrv1.ResticSnapshots{}); len(got) != 3 {
		t.Errorf("%d snapshots, want 3", len(got))
	}
}

// removeContents empties dir, creating it if it is missing.
func removeContents(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}
