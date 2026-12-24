//go:build integration && windows

package mount

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/worker/proc"
)

// TestStressStop is a temporary experiment: Mount and Unmount as the worker
// does them, right after a read ("quiet") or during reads ("busy").
func TestStressStop(t *testing.T) {
	how := os.Getenv("STRESS_STOP")
	if how == "" {
		t.Skip("STRESS_STOP not set")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Rclone: os.Getenv("SYNCR_TEST_RCLONE"), Supervisor: proc.New(proc.Options{InterruptHelper: self}), Poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	f := newMountFixture(t)
	var n, bad int
	var stopping, slowest time.Duration
	kinds := map[string]int{}
	for start := time.Now(); time.Since(start) < 270*time.Second; n++ {
		req := f.request(fmt.Sprintf("%032d", n))
		mt, err := m.Mount(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(filepath.Join(req.Point, "a.txt")); err != nil {
			bad++
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		if how == "busy" {
			for range 4 {
				wg.Go(func() {
					for {
						select {
						case <-stop:
							return
						default:
							_, _ = os.ReadFile(filepath.Join(req.Point, "sub", "b.txt"))
						}
					}
				})
			}
			time.Sleep(20 * time.Millisecond)
		}
		at := time.Now()
		err = mt.Unmount()
		d := time.Since(at)
		stopping, slowest = stopping+d, max(slowest, d)
		if err != nil {
			kinds["unmount: "+err.Error()]++
		}
		kinds[fmt.Sprintf("exit %d", mt.out.res.ExitCode)]++
		close(stop)
		wg.Wait()
	}
	t.Logf("RESULT product stop=%s mounts=%d read_failures=%d mean_stop=%s slowest=%s %v", how, n, bad, stopping/time.Duration(max(n, 1)), slowest, kinds)
}
