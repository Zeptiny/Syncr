//go:build integration

package restic

import (
	"os"
	"path/filepath"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
)

// TestIntegrationBackupOfALink: a backup of a path that is itself a link
// to a folder holds the folder's files, at the folder's own path, and a
// restore brings them back. restic alone would save the link and nothing
// else, and succeed.
func TestIntegrationBackupOfALink(t *testing.T) {
	h := newHarnessWith(t, func(h *harness, cfg *Config) {
		root, err := filepath.EvalSymlinks(h.root)
		if err != nil {
			t.Fatal(err)
		}
		h.root = root
		if cfg.Paths, err = localfs.NewPolicy([]string{root}); err != nil {
			t.Fatal(err)
		}
	})
	photos := h.local("disk", "photos")
	writeFile(t, filepath.Join(photos, "a.jpg"), randomBytes(t, 10_000))
	writeFile(t, filepath.Join(photos, "2026", "b.jpg"), randomBytes(t, 20_000))
	makeDirLink(t, photos, h.local("Photos"))
	h.init(itPassword)

	// The folder inside it is named too: restic takes both.
	res, _ := h.backup(&syncrv1.ResticBackup{Paths: []string{h.local("Photos"), filepath.Join(photos, "2026")}})
	if out := res.Output.GetResticBackup(); out.GetFilesNew() != 2 || out.GetTotalBytesProcessed() != 30_000 || len(res.Warnings) != 0 {
		t.Errorf("backup = %v, warnings %q; want the 2 files behind the link", out, res.Warnings)
	}
	if snaps := h.snapshots(&syncrv1.ResticSnapshots{}); len(snaps) != 1 || !equalSets(snaps[0].GetPaths(), []string{photos, filepath.Join(photos, "2026")}) {
		t.Errorf("snapshots = %v, want the folder's own path", snaps)
	}
	target := h.local("restored")
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticRestore{ResticRestore: &syncrv1.ResticRestore{Repository: h.repo(itPassword), SnapshotId: "latest", Target: target}}
	})
	sameTree(t, photos, restoredPath(target, photos))
	if info, err := os.Lstat(restoredPath(target, h.local("Photos"))); err == nil {
		t.Errorf("the snapshot holds the link too: %v", info)
	}
}
