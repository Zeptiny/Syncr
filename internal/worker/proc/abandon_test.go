package proc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// holdWait makes s play children that do not end when killed: the result
// of waiting for a child reaches Run only once release is called. The
// child itself is real and is stopped and killed as usual; only its end
// is held back, as Windows held rclone mount over WinFsp in termination
// (TerminateJobObject and TerminateProcess done, the process handle never
// signaled).
func holdWait(s *Supervisor) (release func()) {
	gate := make(chan struct{})
	start := s.startChild
	s.startChild = func(cmd *exec.Cmd, t *tree, log *slog.Logger) (<-chan error, error) {
		waitDone, err := start(cmd, t, log)
		if err != nil {
			return nil, err
		}
		held := make(chan error, 1)
		go func() {
			err := <-waitDone
			<-gate
			held <- err
		}()
		return held, nil
	}
	return sync.OnceFunc(func() { close(gate) })
}

// syncBuffer is a bytes.Buffer safe for the supervisor's log, which the
// background drain writes to after Run returned.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRunAbandonsChildThatDoesNotEnd: once ctx is done, Run returns within
// the grace period plus KillWait even when the child never ends, with a
// *CanceledError that says so, and calls no callback afterwards; the wait
// it left behind finishes in the background once the child ends.
func TestRunAbandonsChildThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	const grace, killWait = 200 * time.Millisecond, 300 * time.Millisecond
	var logs syncBuffer
	s := New(Options{GracePeriod: grace, KillWait: killWait, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	release := holdWait(s)
	defer release()

	errStop := errors.New("unmount")
	ctx, spec, _ := cancelOnReady(t, "ignore", errStop)
	var mu sync.Mutex
	returned := false
	lineAfterReturn := func(Line) {
		mu.Lock()
		defer mu.Unlock()
		if returned {
			t.Error("a callback ran after Run returned")
		}
	}
	stdout := spec.Stdout
	spec.Stdout = func(l Line) { lineAfterReturn(l); stdout(l) }
	spec.Stderr = lineAfterReturn

	start := time.Now()
	res, err := s.Run(ctx, spec)
	elapsed := time.Since(start)
	mu.Lock()
	returned = true
	mu.Unlock()

	canceled, ok := errors.AsType[*CanceledError](err)
	if !ok || !canceled.Abandoned {
		t.Fatalf("Run() error = %#v, want an abandoned *CanceledError", err)
	}
	if !errors.Is(err, errStop) {
		t.Errorf("error %v does not unwrap to the cancellation cause", err)
	}
	if canceled.Waited != grace+killWait || canceled.ExitCode != -1 || res.ExitCode != -1 {
		t.Errorf("Waited %v, exit codes: error %d, result %d; want %v and -1", canceled.Waited, canceled.ExitCode, res.ExitCode, grace+killWait)
	}
	if msg := err.Error(); !strings.Contains(msg, "did not end within 500ms") || !strings.Contains(msg, "may still be running") {
		t.Errorf("message %q", msg)
	}
	if elapsed < grace+killWait || elapsed > grace+killWait+5*time.Second {
		t.Errorf("Run took %v, want just over %v", elapsed, grace+killWait)
	}
	if !strings.Contains(logs.String(), "did not end after it was stopped and killed") {
		t.Errorf("no warning logged:\n%s", logs.String())
	}

	// The child ends: the wait left behind finishes and says so.
	release()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "did not end when it was killed has ended") {
		if time.Now().After(deadline) {
			t.Fatalf("the background wait did not finish:\n%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRunWaitsForChildWithoutCancel: without a cancellation Run waits for
// the child however long it takes: the bound starts only when ctx is done.
func TestRunWaitsForChildWithoutCancel(t *testing.T) {
	t.Parallel()
	const grace, killWait, held = 50 * time.Millisecond, 50 * time.Millisecond, 400 * time.Millisecond
	s := New(Options{GracePeriod: grace, KillWait: killWait})
	release := holdWait(s)
	defer release()

	var c collector
	spec := helperSpec(t, "stdio", "0")
	c.attach(&spec)
	// Before the timer: a slow machine may take longer than held to get
	// from here to Run.
	start := time.Now()
	time.AfterFunc(held, release)
	res, err := s.Run(t.Context(), spec)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Run() = %+v, %v", res, err)
	}
	if elapsed := time.Since(start); elapsed < held {
		t.Errorf("Run returned after %v, before the child ended (%v)", elapsed, held)
	}
	if len(c.stdout) != 2 || len(c.stderr) != 1 {
		t.Errorf("stdout %q, stderr %q", c.stdout, c.stderr)
	}
}

// TestRunCancelledChildThatEndsIsNotAbandoned: a child that ends once
// stopped or killed is waited for, however short KillWait is.
func TestRunCancelledChildThatEndsIsNotAbandoned(t *testing.T) {
	t.Parallel()
	ctx, spec, _ := cancelOnReady(t, "ignore", context.Canceled)
	_, err := New(Options{GracePeriod: 200 * time.Millisecond, KillWait: 5 * time.Second}).Run(ctx, spec)
	if canceled, ok := errors.AsType[*CanceledError](err); !ok || canceled.Abandoned {
		t.Fatalf("Run() error = %#v, want a *CanceledError that is not abandoned", err)
	}
}

// TestRunChildEndWinsOverGivingUp: when the child's end and the end of the
// wait for it are both there to see, Run reports the child as ended. Run is
// kept busy in a callback until both are, and select picks at random, so
// several runs check it.
func TestRunChildEndWinsOverGivingUp(t *testing.T) {
	t.Parallel()
	const runs = 8
	const grace, killWait = 2 * time.Second, time.Second
	var wg sync.WaitGroup
	for range runs {
		s := New(Options{GracePeriod: grace, KillWait: killWait})
		busy := make(chan struct{})
		start := s.startChild
		s.startChild = func(cmd *exec.Cmd, tr *tree, log *slog.Logger) (<-chan error, error) {
			waitDone, err := start(cmd, tr, log)
			if err != nil {
				return nil, err
			}
			held := make(chan error, 1)
			go func() {
				err := <-waitDone // nothing else writes to cmd.Stdout from here on
				_, _ = io.WriteString(cmd.Stdout, "late\n")
				<-busy
				held <- err
			}()
			return held, nil
		}
		ctx, spec, _ := cancelOnReady(t, "block", context.Canceled)
		stdout := spec.Stdout
		spec.Stdout = func(l Line) {
			if string(l.Data) == "late" {
				close(busy)
				time.Sleep(grace + killWait + 200*time.Millisecond)
			}
			stdout(l)
		}
		wg.Go(func() {
			_, err := s.Run(ctx, spec)
			if canceled, ok := errors.AsType[*CanceledError](err); !ok || canceled.Abandoned {
				t.Errorf("Run() error = %#v, want a *CanceledError that is not abandoned", err)
			}
		})
	}
	wg.Wait()
}
