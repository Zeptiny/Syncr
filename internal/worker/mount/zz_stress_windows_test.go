//go:build integration && windows

package mount

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Zeptiny/Syncr/internal/worker/proc"
)

// TestZZBreakHelper sends CTRL_BREAK to the process group in the console
// of the process ZZ_BREAK_PID. It is run as a process of its own.
func TestZZBreakHelper(t *testing.T) {
	pid, err := strconv.Atoi(os.Getenv("ZZ_BREAK_PID"))
	if err != nil {
		t.Skip("helper")
	}
	k := windows.NewLazySystemDLL("kernel32.dll")
	_, _, _ = k.NewProc("FreeConsole").Call()
	if r, _, err := k.NewProc("AttachConsole").Call(uintptr(pid)); r == 0 {
		fmt.Println("AttachConsole:", err)
		os.Exit(3)
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func diagnose(t *testing.T, pid int) {
	out, err := exec.Command("powershell", "-NoProfile", "-Command", fmt.Sprintf(
		`$p = Get-CimInstance Win32_Process -Filter "ProcessId=%d"; "process: $($p.Name) threads=$($p.ThreadCount) handles=$($p.HandleCount)"; Get-CimInstance Win32_Thread -Filter "ProcessHandle='%d'" | ForEach-Object { "thread $($_.Handle) state=$($_.ThreadState) wait=$($_.ThreadWaitReason)" }`, pid, pid)).CombinedOutput()
	t.Logf("DIAG pid %d (%v):\n%s", pid, err, out)
}

// TestStressStop is a temporary experiment: how often does a mount's
// rclone hang, by how it is stopped.
func TestStressStop(t *testing.T) {
	how := os.Getenv("STRESS_STOP")
	if how == "" {
		t.Skip("STRESS_STOP not set")
	}
	m, err := New(Config{Rclone: os.Getenv("SYNCR_TEST_RCLONE"), Supervisor: proc.New(proc.Options{KillWait: 6 * time.Second}), Grace: 2 * time.Second, Poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	f := newMountFixture(t)
	var n, bad, hung, forced int
	var stopping time.Duration
	kinds := map[string]int{}
	for start := time.Now(); time.Since(start) < 270*time.Second; n++ {
		req := f.request(fmt.Sprintf("%032d", n))
		if how == "supervisor" {
			mt, err := m.Mount(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(filepath.Join(req.Point, "a.txt")); err != nil {
				bad++
			}
			at := time.Now()
			if err := mt.Unmount(); errors.Is(err, errNotEnded) {
				hung++
			} else if err != nil {
				kinds[err.Error()]++
			}
			stopping += time.Since(at)
			continue
		}
		if err := m.plat.prepare(req.Point); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(m.cfg.Rclone, Args(req)...)
		cmd.Dir, cmd.Env = f.scratch, append(os.Environ(), "RCLONE_CACHE_DIR="+filepath.Join(f.scratch, "cache"))
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; ; i++ {
			if ok, _ := m.plat.mounted(req.Point); ok {
				break
			}
			if i > 20000 {
				t.Fatal("not mounted")
			}
			time.Sleep(time.Millisecond)
		}
		if _, err := os.ReadFile(filepath.Join(req.Point, "a.txt")); err != nil {
			bad++
		}
		ended := make(chan error, 1)
		go func() { ended <- cmd.Wait() }()
		at := time.Now()
		switch how {
		case "delayed":
			time.Sleep(200 * time.Millisecond)
			_ = cmd.Process.Kill()
		case "kill":
			_ = cmd.Process.Kill()
		case "break":
			h := exec.Command(os.Args[0], "-test.run=^TestZZBreakHelper$")
			h.Env = append(os.Environ(), "ZZ_BREAK_PID="+strconv.Itoa(cmd.Process.Pid))
			if out, err := h.CombinedOutput(); err != nil {
				kinds[fmt.Sprintf("helper: %v %s", err, out)]++
			}
		}
		select {
		case err := <-ended:
			kinds[fmt.Sprintf("exit: %v", err)]++
			stopping += time.Since(at)
			continue
		case <-time.After(8 * time.Second):
		}
		if how == "break" {
			forced++ // did not stop when asked
			_ = cmd.Process.Kill()
			select {
			case <-ended:
				continue
			case <-time.After(8 * time.Second):
			}
		}
		hung++
		if hung <= 3 {
			diagnose(t, cmd.Process.Pid)
			select {
			case <-ended:
				t.Logf("DIAG pid %d ended after %s", cmd.Process.Pid, time.Since(at))
			case <-time.After(20 * time.Second):
				t.Logf("DIAG pid %d still there after %s", cmd.Process.Pid, time.Since(at))
			}
		}
	}
	t.Logf("RESULT stop=%s mounts=%d hung=%d forced=%d read_failures=%d mean_stop=%s %v", how, n, hung, forced, bad, stopping/time.Duration(max(n, 1)), kinds)
}
