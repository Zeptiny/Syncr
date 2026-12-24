//go:build windows

package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestRunInterrupt: with Spec.Interrupt a canceled child is asked to stop
// and may clean up, is killed after the grace period when it does not stop,
// and at once when it cannot be asked.
func TestRunInterrupt(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.exe")
	for name, tt := range map[string]struct {
		mode, helper string
		off          bool // Spec.Interrupt not set
		exit         int
		stdout       []string
		killed       bool // only after the grace period
	}{
		"stops":           {mode: "trap", helper: self, exit: 3, stdout: []string{"ready", "stopping"}},
		"runs on":         {mode: "defy", helper: self, exit: 1, stdout: []string{"ready", "interrupted"}, killed: true},
		"helper missing":  {mode: "trap", helper: missing, exit: 1, stdout: []string{"ready"}},
		"no helper":       {mode: "trap", exit: 1, stdout: []string{"ready"}},
		"not asked to be": {mode: "trap", helper: self, off: true, exit: 1, stdout: []string{"ready"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, spec, lines := cancelOnReady(t, tt.mode, context.Canceled)
			spec.Interrupt = !tt.off
			var canceled time.Time // the child's start does not count
			onLine := spec.Stdout
			spec.Stdout = func(l Line) {
				if string(l.Data) == "ready" {
					canceled = time.Now()
				}
				onLine(l)
			}
			grace := time.Minute // longer than any run that is not killed after it
			if tt.killed {
				grace = time.Second
			}
			res, err := New(Options{GracePeriod: grace, InterruptHelper: tt.helper}).Run(ctx, spec)
			elapsed := time.Since(canceled)
			if ce, ok := errors.AsType[*CanceledError](err); !ok || ce.Abandoned {
				t.Fatalf("Run() error = %v, want a *CanceledError of an ended child", err)
			}
			if res.ExitCode != tt.exit {
				t.Errorf("ExitCode = %d, want %d", res.ExitCode, tt.exit)
			}
			if !slices.Equal(*lines, tt.stdout) {
				t.Errorf("stdout = %q, want %q", *lines, tt.stdout)
			}
			if tt.killed != (elapsed >= grace) {
				t.Errorf("Run took %v after the cancel, with a grace period of %v; killed after it = %v, want %v", elapsed, grace, elapsed >= grace, tt.killed)
			}
		})
	}
}

// TestInterruptMain: the helper takes only its own command line, and
// reports a process it cannot reach.
func TestInterruptMain(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"run"}, {InterruptCommand}, {InterruptCommand, "1", "2"}} {
		if code, ok := InterruptMain(args); ok || code != 0 {
			t.Errorf("InterruptMain(%q) = %d, %v", args, code, ok)
		}
	}
	for _, pid := range []string{"0", "-1", "x", "4294967296"} {
		if code, ok := InterruptMain([]string{InterruptCommand, pid}); !ok || code == 0 {
			t.Errorf("InterruptMain(%q) = %d, %v", pid, code, ok)
		}
	}
}
