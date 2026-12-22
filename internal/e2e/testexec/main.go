// Command testexec runs a test binary for `go test -exec` and reports how it
// ended when it did not succeed.
//
// go test prints a failed test binary's exit status only if the binary
// printed nothing, so a binary that dies in the middle of its tests without
// a message (on Windows: an access violation, a stack overflow, another
// process that terminates it) leaves only "FAIL <package>" in the log.
//
// Allowed dependencies: the standard library.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run runs the command line args, passing its input and output through, and
// returns the exit code for go test, which only tells success from failure:
// 0, or 1 after a line on stderr that says how the program ended. A program
// whose tests failed ends with exit status 1; Windows errors show as their
// NTSTATUS in hex (0xc0000005 is an access violation).
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: go test -exec testexec ... (runs: testexec <program> [arguments])")
		return 1
	}
	// go test stops a test that takes too long itself, so there is no
	// context to end the program with.
	cmd := exec.CommandContext(context.Background(), args[0], args[1:]...) //nolint:gosec // go test names the program
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	start := time.Now()
	err := cmd.Run()
	if err == nil {
		return 0
	}
	name, elapsed := filepath.Base(args[0]), time.Since(start).Round(time.Millisecond)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		_, _ = fmt.Fprintf(stderr, "testexec: %s (pid %d) ended after %s: %s\n", name, exit.Pid(), elapsed, exit.ProcessState)
	} else {
		_, _ = fmt.Fprintf(stderr, "testexec: %s did not run: %v\n", name, err)
	}
	return 1
}
