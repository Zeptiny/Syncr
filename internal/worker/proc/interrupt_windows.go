//go:build windows

package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// interruptTimeout bounds one run of the interrupt helper. It is well below
// DefaultKillWait: the child's grace period starts once the helper is done.
const interruptTimeout = 3 * time.Second

// interruptChild asks the child pid to stop by running the interrupt
// helper. The caller holds a handle to the child (tree.hold), so the PID
// cannot be reused before the helper is done.
func (s *Supervisor) interruptChild(pid int) error {
	env, err := buildEnv(s.environ(), nil)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), interruptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.interruptHelper, InterruptCommand, strconv.Itoa(pid))
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("interrupt helper: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// InterruptMain is the interrupt helper (Options.InterruptHelper). A
// program that serves as one calls it first thing in main with its
// arguments, and exits with code when ok is true. Otherwise args are not
// the helper's, and nothing was done.
//
// It is a process of its own because the console event that stops a child
// reaches only processes on the sender's console: each child has one of its
// own (createNoWindow), a process can be attached to one console at a time,
// and the worker must not give up the one it may write to.
func InterruptMain(args []string) (code int, ok bool) {
	if len(args) != 2 || args[0] != InterruptCommand {
		return 0, false
	}
	pid, err := strconv.ParseUint(args[1], 10, 32)
	if err == nil && pid == 0 {
		err = errors.New("0 is not a process ID") // it would mean every process on the console
	}
	if err == nil {
		err = sendBreak(uint32(pid))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, true
	}
	return 0, true
}

// sendBreak sends CTRL_BREAK to the process group that pid leads
// (configureCmd), on pid's console. Go programs receive it as os.Interrupt;
// CTRL_C is disabled in a new process group.
func sendBreak(pid uint32) error {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	// Fails when this process has no console, which is as good.
	_, _, _ = kernel32.NewProc("FreeConsole").Call()
	if r, _, err := kernel32.NewProc("AttachConsole").Call(uintptr(pid)); r == 0 {
		return fmt.Errorf("attach to the console of process %d: %w", pid, err)
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, pid); err != nil {
		return fmt.Errorf("send CTRL_BREAK to process %d: %w", pid, err)
	}
	return nil
}
