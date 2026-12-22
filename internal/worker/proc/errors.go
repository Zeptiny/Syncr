package proc

import (
	"fmt"
	"path/filepath"
	"time"
)

// StartError reports that a child process could not be started: the
// executable is missing or not executable, the Spec is invalid, or the OS
// refused to create the process.
type StartError struct {
	Path string
	Err  error
}

// Error implements error.
func (e *StartError) Error() string {
	return fmt.Sprintf("proc: start %s: %v", filepath.Base(e.Path), e.Err)
}

// Unwrap returns the underlying error.
func (e *StartError) Unwrap() error { return e.Err }

// IsToolStartError marks StartError for runner error classification without
// coupling internal/worker/runner to internal/worker/proc.
func (*StartError) IsToolStartError() bool { return true }

// ExitError reports that a child exited unsuccessfully on its own (not
// because Run's context was done).
type ExitError struct {
	Path string
	// ExitCode is the exit code, or -1 if the child was terminated by a
	// signal.
	ExitCode int
	// Err is the underlying *exec.ExitError.
	Err error
}

// Error implements error.
func (e *ExitError) Error() string {
	if e.ExitCode < 0 {
		return fmt.Sprintf("proc: %s terminated: %v", filepath.Base(e.Path), e.Err)
	}
	return fmt.Sprintf("proc: %s exited with code %d", filepath.Base(e.Path), e.ExitCode)
}

// Unwrap returns the underlying error.
func (e *ExitError) Unwrap() error { return e.Err }

// IsToolExitError marks ExitError for runner error classification without
// coupling internal/worker/runner to internal/worker/proc.
func (*ExitError) IsToolExitError() bool { return true }

// CanceledError reports that Run's context was done before the child exited
// on its own. The child was stopped (gracefully if it exited within the grace
// period, otherwise killed).
type CanceledError struct {
	Path string
	// ExitCode is the code the child exited with after being stopped, or -1
	// if it was killed by a signal, never started or was abandoned.
	ExitCode int
	// Cause is context.Cause of Run's context, e.g. context.Canceled.
	Cause error
	// Abandoned reports that the child had not ended when Run returned: it
	// was killed after the grace period and had still not ended Waited
	// after it was asked to stop. Such a process is held in the kernel (a
	// file system server whose driver still has requests of it ends only
	// when the driver lets it), so it runs no more code of its own, but it
	// may still hold what it opened: files, locks, a mount. The processes it
	// started were killed (on Linux and Windows). Its last output may be
	// missing.
	Abandoned bool
	// Waited is how long Run waited for an abandoned child after ctx was
	// done: the grace period plus Options.KillWait.
	Waited time.Duration
}

// Error implements error.
func (e *CanceledError) Error() string {
	if e.Abandoned {
		return fmt.Sprintf("proc: %s stopped: %v; it did not end within %s, although it was killed, and may still be running",
			filepath.Base(e.Path), e.Cause, e.Waited)
	}
	return fmt.Sprintf("proc: %s stopped: %v", filepath.Base(e.Path), e.Cause)
}

// Unwrap returns the cancellation cause, so errors.Is(err, context.Canceled)
// works.
func (e *CanceledError) Unwrap() error { return e.Cause }

// IsProcessCanceled marks CanceledError for runner error classification
// without coupling internal/worker/runner to internal/worker/proc.
func (*CanceledError) IsProcessCanceled() bool { return true }
