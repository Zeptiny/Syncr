//go:build integration && windows

package mount

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/worker/proc"
)

// TestStressReadiness is a temporary experiment: it mounts over and over
// with the old or the new readiness check and counts the mounts whose
// first read fails and the rclone processes that hang when stopped.
func TestStressReadiness(t *testing.T) {
	check, budget := os.Getenv("STRESS_CHECK"), 4*time.Minute
	if check == "" {
		t.Skip("STRESS_CHECK not set")
	}
	poll, err := time.ParseDuration(os.Getenv("STRESS_POLL"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Rclone: os.Getenv("SYNCR_TEST_RCLONE"), Supervisor: proc.New(proc.Options{KillWait: 6 * time.Second}), Grace: 2 * time.Second, Poll: poll})
	if err != nil {
		t.Fatal(err)
	}
	if check == "old" {
		m.plat.mounted = func(point string) (bool, error) {
			info, err := os.Stat(point)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return false, nil
			case err != nil:
				return false, err
			}
			return info.IsDir(), nil
		}
	}
	f := newMountFixture(t)
	for _, mode := range []string{"read", "kill"} {
		var n, early, hung, mountErrs int
		kinds := map[string]int{}
		for start := time.Now(); time.Since(start) < budget/2; n++ {
			req := f.request(fmt.Sprintf("%s%028d", mode, n))
			mt, err := m.Mount(t.Context(), req)
			if err != nil {
				mountErrs++
				kinds["mount: "+err.Error()]++
				continue
			}
			if mode == "read" {
				if _, err := os.ReadFile(filepath.Join(req.Point, "a.txt")); err != nil {
					early++
					kinds["read: "+errors.Unwrap(err).Error()]++
					time.Sleep(300 * time.Millisecond) // let the mount settle, so only "kill" stops one that is not ready
				}
			}
			if err := mt.Unmount(); err != nil {
				if errors.Is(err, errNotEnded) {
					hung++
				} else {
					kinds["unmount: "+err.Error()]++
				}
			}
		}
		t.Logf("RESULT check=%s poll=%s mode=%s mounts=%d early_read_failures=%d hung=%d mount_errors=%d %v", check, poll, mode, n, early, hung, mountErrs, kinds)
	}
}
