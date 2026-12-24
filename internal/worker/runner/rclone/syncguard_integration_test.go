//go:build integration

package rclone

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

	// sync copies a source that is one file, whatever the filters say, and
	// deletes nothing; rclone refuses to list one with filters.
	t.Run("a single file with filters", func(t *testing.T) {
		src, dst := it.dir(t, "single-src"), it.dir(t, "single-dst")
		writeFiles(t, src, map[string]int{"dump.sql": 10})
		writeFiles(t, dst, map[string]int{"older.sql": 10})
		noTmp := &syncrv1.RcloneTransferOptions{Filters: []*syncrv1.FilterRule{{Action: syncrv1.FilterAction_FILTER_ACTION_EXCLUDE, Pattern: "*.tmp"}}}
		if _, _, err := it.run(t.Context(), t, mode, local(filepath.Join(src, "dump.sql")), local(dst), noTmp); err != nil {
			t.Fatal(err)
		}
		if got := tree(t, dst); len(got) != 2 {
			t.Errorf("the destination holds %d files, want the copied one beside the older", len(got))
		}
	})

	// Three files that cannot be deleted meet a limit of five at rclone's
	// second try, though nothing is deleted.
	t.Run("files that cannot be deleted", func(t *testing.T) {
		src, dst := it.dir(t, "locked-src"), it.dir(t, "locked-dst")
		writeFiles(t, src, map[string]int{"keep.txt": 1})
		writeFiles(t, dst, map[string]int{"keep.txt": 1, "x1": 1, "x2": 1, "x3": 1})
		for _, name := range []string{"x1", "x2", "x3"} {
			file := filepath.Join(dst, name)
			if out, err := exec.CommandContext(t.Context(), "chattr", "+i", file).CombinedOutput(); err != nil {
				t.Skipf("cannot make a file undeletable here (needs root and chattr): %v %s", err, out)
			}
			t.Cleanup(func() { _ = exec.CommandContext(context.WithoutCancel(t.Context()), "chattr", "-i", file).Run() })
		}
		_, _, err := it.run(t.Context(), t, mode, local(src), local(dst), &syncrv1.RcloneTransferOptions{MaxDelete: ptr[int32](5)})
		if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED || !strings.Contains(err.Error(), "operation not permitted") {
			t.Errorf("Run() = %v (code %v), want EXECUTION_FAILED with the reason", err, runner.CodeOf(err))
		}
		if got := tree(t, dst); len(got) != 4 {
			t.Errorf("the destination holds %d files, want all 4", len(got))
		}
	})
}

// TestIntegrationSyncRetriesItsCheck: a server that answers the first
// listing of the source with an error does not fail a sync that rclone
// would try again, and one that never lists it does, with that error.
func TestIntegrationSyncRetriesItsCheck(t *testing.T) {
	const listing = `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">` +
		`<d:response><d:href>/in/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
		`<d:response><d:href>/in/a.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>5</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
		`</d:multistatus>`
	for _, tt := range []struct {
		name  string
		fails int32
		ok    bool
	}{{"one failed listing", 1, true}, {"every listing fails", 1000, false}} {
		t.Run(tt.name, func(t *testing.T) {
			it := newITest(t)
			var listings atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet:
					_, _ = io.WriteString(w, "hello")
				// rclone asks what /in is, then lists /in/.
				case strings.HasSuffix(r.URL.Path, "/") && listings.Add(1) <= tt.fails:
					http.Error(w, "busy", http.StatusServiceUnavailable)
				default:
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusMultiStatus)
					_, _ = io.WriteString(w, listing)
				}
			}))
			defer srv.Close()
			dst := it.dir(t, "dst")
			writeFiles(t, dst, map[string]int{"old.txt": 3})
			dav := &syncrv1.RemoteDefinition{Alias: "dav", BackendType: "webdav", Options: map[string]string{"url": srv.URL, "vendor": "other"}}
			_, _, err := it.run(t.Context(), t, syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC,
				&syncrv1.Location{Remote: "dav", Path: "in"}, local(dst), &syncrv1.RcloneTransferOptions{LowLevelRetries: ptr[int32](1)}, dav)
			got := tree(t, dst)
			if tt.ok {
				if err != nil || len(got) != 1 || string(got["a.txt"]) != "hello" {
					t.Errorf("Run() = %v, destination %v; want the source's file alone", err, slices.Collect(maps.Keys(got)))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "cannot list the source") || len(got) != 1 || got["old.txt"] == nil {
				t.Errorf("Run() = %v, destination %v; want the listing's error and nothing changed", err, slices.Collect(maps.Keys(got)))
			}
			if n := listings.Load(); n != defaultRetries {
				t.Errorf("the source was listed %d times, want %d", n, defaultRetries)
			}
		})
	}
}
