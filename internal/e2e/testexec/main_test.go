package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// exitEnv makes the test binary play the program testexec runs: it prints
// its arguments and ends with this exit code.
const exitEnv = "SYNCR_TESTEXEC_EXIT"

func TestMain(m *testing.M) {
	if v, ok := os.LookupEnv(exitEnv); ok {
		code, err := strconv.ParseUint(v, 0, 32)
		if err != nil {
			panic(err)
		}
		fmt.Println("args:", strings.Join(os.Args[1:], " "))
		os.Exit(int(code))
	}
	os.Exit(m.Run())
}

func TestRun(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	accessViolation := "exit status 5" // Unix keeps the low byte
	if runtime.GOOS == "windows" {
		accessViolation = "exit status 0xc0000005"
	}
	for _, tt := range []struct {
		name, exit string
		want       int
		// report is how the line on stderr ends; empty for no output.
		report string
	}{
		{name: "success", exit: "0"},
		{name: "failed tests", exit: "1", want: 1, report: ": exit status 1\n"},
		{name: "access violation", exit: "0xC0000005", want: 1, report: ": " + accessViolation + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(exitEnv, tt.exit)
			var stdout, stderr bytes.Buffer
			if code := run([]string{self, "-test.v", "x"}, nil, &stdout, &stderr); code != tt.want {
				t.Errorf("run() = %d, want %d", code, tt.want)
			}
			if got := strings.TrimSpace(stdout.String()); got != "args: -test.v x" {
				t.Errorf("stdout = %q", got)
			}
			got := stderr.String()
			if tt.report == "" {
				if got != "" {
					t.Errorf("stderr = %q, want nothing", got)
				}
				return
			}
			if !strings.HasPrefix(got, "testexec: "+filepath.Base(self)+" (pid ") || !strings.HasSuffix(got, tt.report) {
				t.Errorf("stderr = %q, want the program and %q", got, tt.report)
			}
		})
	}
}

func TestRunWithoutAProgram(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if code := run(nil, nil, nil, &stderr); code != 1 || !strings.HasPrefix(stderr.String(), "usage: ") {
		t.Errorf("run() without arguments = %d, %q", code, stderr.String())
	}
	stderr.Reset()
	missing := filepath.Join(t.TempDir(), "missing.test")
	if code := run([]string{missing}, nil, nil, &stderr); code != 1 || !strings.HasPrefix(stderr.String(), "testexec: missing.test did not run: ") {
		t.Errorf("run() of a missing program = %d, %q", code, stderr.String())
	}
}
