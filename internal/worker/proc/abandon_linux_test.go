//go:build linux

package proc

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRunAbandonStopsProcessTree: when Run gives up on a child that does not
// end once killed, the processes the child started are killed before the
// child has exited, which tree.wait would wait for. The child is killed for
// real; its exit is hidden from tree.wait, so it stays unreaped, as a child
// held in the kernel does, while its grandchild runs on.
func TestRunAbandonStopsProcessTree(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	s := New(Options{GracePeriod: 200 * time.Millisecond, KillWait: 300 * time.Millisecond, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	ended := make(chan struct{})
	reaped := make(chan struct{})
	start := s.startChild
	s.startChild = func(cmd *exec.Cmd, tr *tree, log *slog.Logger) (<-chan error, error) {
		tr.exited = func(pid int) bool {
			<-ended
			return exitedUnreaped(pid)
		}
		waitDone, err := start(cmd, tr, log)
		if err != nil {
			return nil, err
		}
		held := make(chan error, 1)
		go func() {
			err := <-waitDone
			tr.abandon(log) // after the child was reaped: must signal nothing
			if tr.pgid != 0 {
				t.Errorf("the group ID %d is kept after the child was reaped", tr.pgid)
			}
			held <- err
			close(reaped)
		}()
		return held, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	spec := helperSpec(t, "tree", "ignore")
	var grandchild *watched
	spec.Stdout = func(l Line) {
		line := string(l.Data)
		if pid, ok := strings.CutPrefix(line, "grandchild="); ok {
			n, err := strconv.Atoi(pid)
			if err != nil {
				t.Errorf("bad line %q", line)
				return
			}
			grandchild = watch(t, n)
		}
		if line == "ready" {
			cancel()
		}
	}

	_, err := s.Run(ctx, spec)
	if canceled, ok := errors.AsType[*CanceledError](err); !ok || !canceled.Abandoned {
		t.Errorf("Run() error = %#v, want an abandoned *CanceledError", err)
	}
	switch {
	case grandchild == nil:
		t.Error("no grandchild PID in the output")
	case !grandchild.gone(10 * time.Second):
		t.Errorf("grandchild %d is still running after Run gave up on its parent", grandchild.pid)
	}

	close(ended)
	select {
	case <-reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the background wait did not finish")
	}
	if strings.Contains(logs.String(), "cannot stop the processes") {
		t.Errorf("logs:\n%s", logs.String())
	}
}
