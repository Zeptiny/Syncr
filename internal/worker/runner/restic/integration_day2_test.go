//go:build integration

package restic

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

func TestIntegrationDay2Ops(t *testing.T) {
	h := newHarness(t)
	p := h.prober()
	ctx := t.Context()
	repo := h.repo(itPassword)

	// Initialize and check Stats on an empty repository.
	if _, err := p.Init(ctx, itProbeID, h.remotes(), &syncrv1.ProbeResticInit{Repository: repo}); err != nil {
		t.Fatalf("init: %v", err)
	}
	emptyStats, err := p.Stats(ctx, itProbeID, h.remotes(), &syncrv1.ProbeResticStats{Repository: repo})
	if err != nil {
		t.Fatalf("stats on empty repo: %v", err)
	}
	if emptyStats.GetTotalSizeBytes() != 0 || emptyStats.GetTotalUncompressedBytes() != 0 ||
		emptyStats.GetTotalBlobCount() != 0 || emptyStats.GetSnapshotsCount() != 0 {
		t.Errorf("empty stats = %v", emptyStats)
	}

	// Create two backups, then check Stats on populated repo.
	src1 := h.local("d1")
	src2 := h.local("d2")
	writeFile(t, filepath.Join(src1, "a.txt"), []byte(strings.Repeat("alpha ", 500)))
	writeFile(t, filepath.Join(src2, "b.txt"), []byte(strings.Repeat("beta ", 500)))
	r1, _ := h.backup(&syncrv1.ResticBackup{Paths: []string{src1}, Host: "h-a", Tags: []string{"alpha"}})
	snap1 := r1.Output.GetResticBackup().GetSnapshotId()
	r2, _ := h.backup(&syncrv1.ResticBackup{Paths: []string{src2}, Host: "h-b", Tags: []string{"beta"}})
	snap2 := r2.Output.GetResticBackup().GetSnapshotId()

	stats, err := p.Stats(ctx, itProbeID, h.remotes(), &syncrv1.ProbeResticStats{Repository: repo})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.GetTotalSizeBytes() <= 0 || stats.GetTotalUncompressedBytes() <= 0 ||
		stats.GetTotalBlobCount() <= 0 || stats.GetSnapshotsCount() != 2 {
		t.Errorf("populated stats = %v", stats)
	}

	// Tag: add and remove tags on snap1, verify new snapshot ID and tags.
	tagRes, _ := h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
			Repository:  repo,
			SnapshotIds: []string{snap1},
			AddTags:     []string{"offsite", "keep"},
			RemoveTags:  []string{"alpha"},
		}}
	})
	tagOut := tagRes.Output.GetResticTag()
	if tagOut.GetChangedSnapshots() != 1 || len(tagOut.GetChanges()) != 1 || tagOut.GetChanges()[0].GetOldSnapshotId() != snap1 {
		t.Fatalf("tag output = %v, want one change of %s", tagOut, snap1)
	}
	newSnap1 := tagOut.GetChanges()[0].GetNewSnapshotId()
	if newSnap1 == snap1 || !resticIDPattern.MatchString(newSnap1) {
		t.Errorf("unexpected new snapshot ID %q (old %q)", newSnap1, snap1)
	}
	var foundNew bool
	for _, sn := range h.snapshots(&syncrv1.ResticSnapshots{}) {
		if sn.GetId() == newSnap1 {
			foundNew = true
			if !equalSets(sn.GetTags(), []string{"offsite", "keep"}) {
				t.Errorf("updated snapshot tags = %v, want [offsite keep]", sn.GetTags())
			}
		}
	}
	if !foundNew {
		t.Errorf("tagged snapshot %s not found in snapshot list", newSnap1)
	}

	// Tag partial and all nonexistent snapshot IDs.
	bogus := strings.Repeat("0", 64)
	partialTagRes, _ := h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
			Repository:  repo,
			SnapshotIds: []string{newSnap1, bogus},
			AddTags:     []string{"extra"},
		}}
	})
	if len(partialTagRes.Warnings) != 1 || !strings.Contains(partialTagRes.Warnings[0], bogus) {
		t.Errorf("partial tag warnings = %q", partialTagRes.Warnings)
	}
	newSnap1V2 := partialTagRes.Output.GetResticTag().GetChanges()[0].GetNewSnapshotId()

	_, _, err = h.run(ctx, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
			Repository:  repo,
			SnapshotIds: []string{bogus},
			AddTags:     []string{"extra"},
		}}
	})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)

	// ForgetSnapshots: dry-run, all nonexistent, partial nonexistent, and prune.
	dryForget, _ := h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: repo, SnapshotIds: []string{newSnap1V2}, DryRun: true,
		}}
	})
	if !slices.Equal(dryForget.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(), []string{newSnap1V2}) {
		t.Errorf("dry forget = %v", dryForget.Output)
	}
	if len(h.snapshots(&syncrv1.ResticSnapshots{})) != 2 {
		t.Fatal("dry-run forget_snapshots deleted a snapshot")
	}

	_, _, err = h.run(ctx, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: repo, SnapshotIds: []string{bogus},
		}}
	})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)

	partialForget, _ := h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: repo, SnapshotIds: []string{newSnap1V2, bogus},
		}}
	})
	if got := partialForget.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !slices.Equal(got, []string{newSnap1V2}) {
		t.Errorf("partial forget removed = %v, want [%s]", got, newSnap1V2)
	}
	if len(partialForget.Warnings) != 1 || !strings.Contains(partialForget.Warnings[0], bogus) {
		t.Errorf("partial forget warnings = %q", partialForget.Warnings)
	}
	if got := h.snapshots(&syncrv1.ResticSnapshots{}); len(got) != 1 || got[0].GetId() != snap2 {
		t.Errorf("remaining snapshots = %v, want only %s", got, snap2)
	}

	pruneForget, _ := h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: repo, SnapshotIds: []string{snap2}, Prune: true,
		}}
	})
	if got := pruneForget.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !slices.Equal(got, []string{snap2}) {
		t.Errorf("prune forget removed = %v", got)
	}
	if got := h.snapshots(&syncrv1.ResticSnapshots{}); len(got) != 0 {
		t.Errorf("snapshots after forgetting all = %v", got)
	}

	// RepairIndex: standard and --read-all-packs.
	h.backup(&syncrv1.ResticBackup{Paths: []string{src1}})
	for _, readAll := range []bool{false, true} {
		repRes, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{
				Repository: repo, ReadAllPacks: readAll,
			}}
		})
		if repRes.Output.GetResticRepairIndex().GetReadAllPacks() != readAll {
			t.Errorf("repair_index output = %v, want read_all_packs=%v", repRes.Output, readAll)
		}
	}
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCheck{ResticCheck: &syncrv1.ResticCheck{Repository: repo, ReadDataPercent: 100}}
	})
}

func TestIntegrationUnlock(t *testing.T) {
	// Part 1: non-stale active lock is kept when RemoveAll=false and removed when RemoveAll=true.
	t.Run("active lock", func(t *testing.T) {
		h := newHarness(t, "--limit-upload=500")
		h.init(itPassword)
		repo := h.repo(itPassword)
		src := h.local("big")
		writeFile(t, filepath.Join(src, "big.bin"), randomBytes(t, 4_000_000))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			spec := &syncrv1.JobSpec{Remotes: h.remotes(), Operation: &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{
				Repository: repo, Paths: []string{src},
			}}}
			var once sync.Once
			_, err := h.runners[kindBackup].Run(ctx, runner.Job{ID: "it-unlock-holder", Spec: spec}, func(runner.Progress) {
				once.Do(func() { close(started) })
			})
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(30 * time.Second):
			t.Fatal("backup did not start")
		}

		resKeep, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{Repository: repo, RemoveAll: false}}
		})
		if out := resKeep.Output.GetResticUnlock(); out.GetRemovedLocks() != 0 || out.GetRemainingLocks() != 1 {
			t.Errorf("unlock without remove_all on active lock = %v, want removed=0 remaining=1", out)
		}

		resAll, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{Repository: repo, RemoveAll: true}}
		})
		if out := resAll.Output.GetResticUnlock(); out.GetRemovedLocks() != 1 || out.GetRemainingLocks() != 0 {
			t.Errorf("unlock with remove_all on active lock = %v, want removed=1 remaining=0", out)
		}
		cancel()
		// How the holder ends does not matter here: its lock is gone.
		if err := <-done; err != nil {
			t.Logf("the backup that held the lock: %v", err)
		}
	})

	// Part 2: stale lock from a killed restic process is removed even when RemoveAll=false.
	t.Run("stale lock", func(t *testing.T) {
		h := newHarness(t)
		h.init(itPassword)
		repo := h.repo(itPassword)
		src := h.local("stale")
		writeFile(t, filepath.Join(src, "big.bin"), randomBytes(t, 4_000_000))

		cmd := exec.Command(h.cfg.ResticPath, "-r", h.repoDir, "--limit-upload=100", "backup", src)
		cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+itPassword, "RESTIC_CACHE_DIR="+h.cfg.CacheDir)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		locksDir := filepath.Join(h.repoDir, "locks")
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			entries, _ := os.ReadDir(locksDir)
			if len(entries) > 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		entries, err := os.ReadDir(locksDir)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected stale lock in %s, got %v (err=%v)", locksDir, entries, err)
		}

		res, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{Repository: repo, RemoveAll: false}}
		})
		if out := res.Output.GetResticUnlock(); out.GetRemovedLocks() != 1 || out.GetRemainingLocks() != 0 {
			t.Errorf("unlock stale lock = %v, want removed=1 remaining=0", out)
		}
	})
}
