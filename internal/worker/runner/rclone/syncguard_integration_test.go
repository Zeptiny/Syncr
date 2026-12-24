//go:build integration

package rclone

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// TestIntegrationSyncGuards runs the checks of a one-way sync with the real
// rclone: an emptied source (a drive that is not mounted) deletes nothing,
// and the delete limit stops a sync at its number of files.
func TestIntegrationSyncGuards(t *testing.T) {
	it := newITest(t)
	const mode = syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC
	files := map[string]int{"a.txt": 10, "dir/b.txt": 10, "dir/deep/c.txt": 10, "d.txt": 10, "e.tmp": 10}

	t.Run("empty source", func(t *testing.T) {
		src, dst := it.dir(t, "empty-src"), it.dir(t, "empty-dst")
		it.dir(t, "empty-src/only/folders")
		writeFiles(t, dst, files)
		_, _, err := it.run(t.Context(), t, mode, local(src), local(dst), nil)
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY {
			t.Fatalf("Run() = %v (code %v), want SOURCE_EMPTY", err, runner.CodeOf(err))
		}
		if got := tree(t, dst); len(got) != len(files) {
			t.Fatalf("the destination has %d files left of %d", len(got), len(files))
		}
		// A file the filters leave out does not make the source one with files.
		writeFiles(t, src, map[string]int{"note.tmp": 1})
		noTmp := &syncrv1.RcloneTransferOptions{Filters: []*syncrv1.FilterRule{{Action: syncrv1.FilterAction_FILTER_ACTION_EXCLUDE, Pattern: "*.tmp"}}}
		if _, _, err := it.run(t.Context(), t, mode, local(src), local(dst), noTmp); runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY {
			t.Fatalf("filtered: Run() = %v (code %v), want SOURCE_EMPTY", err, runner.CodeOf(err))
		}
		noTmp.AllowEmptySource = true
		if _, _, err := it.run(t.Context(), t, mode, local(src), local(dst), noTmp); err != nil {
			t.Fatalf("allowed: %v", err)
		}
		if got := tree(t, dst); len(got) != 1 {
			t.Errorf("allowed: the destination holds %d files, want only the one the filters protect", len(got))
		}
	})

	t.Run("new destination", func(t *testing.T) {
		src := it.dir(t, "new-src")
		dst := filepath.Join(it.root, "new-dst")
		if _, _, err := it.run(t.Context(), t, mode, local(src), local(dst), nil); err != nil {
			t.Errorf("an empty source and no destination: %v, want success", err)
		}
	})

	t.Run("delete limit", func(t *testing.T) {
		src, dst := it.dir(t, "limit-src"), it.dir(t, "limit-dst")
		writeFiles(t, src, map[string]int{"new.txt": 10})
		writeFiles(t, dst, files)
		limit := &syncrv1.RcloneTransferOptions{MaxDelete: ptr[int32](2), DryRun: true}
		_, _, err := it.run(t.Context(), t, mode, local(src), local(dst), limit)
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SAFETY_ABORT || len(tree(t, dst)) != len(files) {
			t.Fatalf("dry run = %v (code %v), %d files left", err, runner.CodeOf(err), len(tree(t, dst)))
		}
		limit.DryRun = false
		_, _, err = it.run(t.Context(), t, mode, local(src), local(dst), limit)
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SAFETY_ABORT || !strings.Contains(err.Error(), "would delete 5 files") {
			t.Fatalf("Run() = %v (code %v), want SAFETY_ABORT naming 5 files", err, runner.CodeOf(err))
		}
		if _, err := os.Stat(filepath.Join(dst, "new.txt")); err != nil {
			t.Errorf("the new file was not copied: %v", err)
		}
		if got := len(tree(t, dst)); got != len(files)-2+1 {
			t.Errorf("the destination holds %d files, want %d: two deleted, one copied", got, len(files)-1)
		}
		limit.MaxDelete = ptr[int32](3)
		if _, _, err = it.run(t.Context(), t, mode, local(src), local(dst), limit); err != nil {
			t.Errorf("within the limit: %v", err)
		}
	})
}
