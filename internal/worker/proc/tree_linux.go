//go:build linux

package proc

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// tree is the process tree of one run: the child, which leads a process
// group of its own (configureCmd), and the processes it started, which stay
// in that group unless they leave it.
type tree struct {
	// mu makes signaling the group and giving up its ID exclusive: abandon
	// runs on Run's goroutine while wait may be about to reap the child.
	mu sync.Mutex
	// pgid is the ID of the child's process group, its PID; zero before the
	// child was started and once it may have been reaped.
	pgid int
	// exited is exitedUnreaped; tests replace it to play a child that does
	// not end when killed.
	exited func(pid int) bool
}

func newTree() *tree { return &tree{exited: exitedUnreaped} }

// started records the started child, which leads the group pid.
func (t *tree) started(pid int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pgid = pid
}

// wait waits until the child has exited, kills what is left of its process
// group, and only then reaps the child (cmd.Wait), which also collects its
// output. Killing the rest first also closes the output pipes a grandchild
// inherited, so Run does not wait out the grace period for them.
//
// Why the group signal cannot reach an unrelated process: the group's ID is
// the child's PID. waitid with WNOWAIT returns once the child has exited
// but leaves it a zombie, and a zombie keeps its PID until it is reaped. So
// when kill(-pid) runs, that number still belongs to the exited child and
// no new process can have received it; the only processes with that group
// ID are the child itself and those that joined its group, which can only
// be its descendants (setpgid only joins a group of the caller's own
// session, and a new group takes its leader's PID). The child is reaped
// only by cmd.Wait below, on this goroutine, after the signal: nothing else
// in the worker waits for children. If waitid fails (ENOSYS on some
// emulated kernels, or ECHILD should SIGCHLD ever be ignored and the child
// reaped by the kernel), the group is not signaled at all.
func (t *tree) wait(cmd *exec.Cmd, log *slog.Logger) error {
	unreaped := t.exited(cmd.Process.Pid)
	t.mu.Lock()
	if unreaped {
		t.killGroup(log)
	}
	t.pgid = 0 // cmd.Wait reaps the child: the number may be reused
	t.mu.Unlock()
	return cmd.Wait()
}

// abandon kills the child's process group when Run gives up on a child that
// does not end although it was killed: wait would do so only once the child
// has exited. The child has not been reaped as long as pgid is set, running
// or not, so the group's ID is still its own (see wait).
func (t *tree) abandon(log *slog.Logger) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pgid != 0 {
		t.killGroup(log)
	}
}

// killGroup kills every process in the child's group. The caller holds mu
// and knows that the child has not been reaped.
func (t *tree) killGroup(log *slog.Logger) {
	if err := syscall.Kill(-t.pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		log.Warn("cannot stop the processes a tool left running", "pid", t.pgid, "error", err.Error())
	}
}

// exitedUnreaped blocks until the child pid has exited and reports whether
// it is now an unreaped zombie. The caller must be the only one that reaps
// pid, and must not have reaped it yet, so pid cannot name another process.
func exitedUnreaped(pid int) bool {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err == nil
		}
	}
}
