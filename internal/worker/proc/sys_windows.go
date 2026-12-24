//go:build windows

package proc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// createNoWindow is CREATE_NO_WINDOW: the child gets no console window. The
// worker captures all output through pipes, and when it runs without a console
// (as a hidden scheduled task) a console child would otherwise open a window
// for every job.
const createNoWindow = 0x08000000

// configureCmd starts the child in a new process group, so console Ctrl+C
// events reach only the worker, without a console window, and makes
// cancellation kill the child immediately, with every process it started
// (the run's Job Object, see tree): Windows has no portable graceful-stop
// signal for console programs.
//
// With interrupt (Spec.Interrupt), cancellation sends the child CTRL_BREAK
// instead, and exec kills it if it is still running after WaitDelay. The
// rest of its tree is killed once it has exited, or when Run gives up on it
// (tree.wait, tree.abandon). A child that cannot be interrupted is killed
// immediately after all.
func (s *Supervisor) configureCmd(cmd *exec.Cmd, t *tree, interrupt bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
	cmd.Cancel = func() error {
		if !interrupt || s.interruptHelper == "" {
			return t.cancel(cmd)
		}
		// The child may exit and be collected while the helper runs; the
		// handle keeps its PID from naming another process by then.
		held, ok := t.hold()
		if !ok {
			return t.cancel(cmd)
		}
		pid := cmd.Process.Pid
		interruptErr := s.interruptChild(pid)
		_ = windows.CloseHandle(held)
		if interruptErr == nil {
			return nil
		}
		err := t.cancel(cmd)
		if !errors.Is(err, os.ErrProcessDone) { // it had not just ended on its own
			s.log.Warn("a tool could not be asked to stop, so it was killed",
				"tool", filepath.Base(cmd.Path), "pid", pid, "error", interruptErr.Error())
		}
		return err
	}
}

// transientRemoveError reports whether a failed removal may succeed if
// retried, once other processes close their handles: these are the errors
// such a handle causes while it is open. A directory whose file was deleted
// while still open stays "not empty" until that handle is closed.
func transientRemoveError(err error) bool {
	transient := []syscall.Errno{
		syscall.ERROR_ACCESS_DENIED,
		32, // ERROR_SHARING_VIOLATION
		33, // ERROR_LOCK_VIOLATION
		syscall.ERROR_DIR_NOT_EMPTY,
	}
	for _, errno := range transient {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}
