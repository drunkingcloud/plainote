package core

import (
	"os/exec"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestBuildSelfUpdateRestartArgs(t *testing.T) {
	cases := []struct {
		name string
		pid  int
		in   []string
		want []string
	}{
		{
			name: "empty args",
			pid:  1234,
			in:   nil,
			want: []string{"-replace-pid=1234"},
		},
		{
			name: "preserve user flags and replace old replace-pid forms",
			pid:  5678,
			in:   []string{"-port", "19529", "-replace-pid=999", "--replace-pid", "888", "-data-dir=/tmp/p"},
			want: []string{"-port", "19529", "-data-dir=/tmp/p", "-replace-pid=5678"},
		},
		{
			name: "strip trailing replace-pid without value safely",
			pid:  42,
			in:   []string{"-no-open", "-replace-pid"},
			want: []string{"-no-open", "-replace-pid=42"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildSelfUpdateRestartArgs(tc.pid, tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWaitForProcessExit(t *testing.T) {
	// Non-positive PID returns immediately.
	start := time.Now()
	WaitForProcessExit(0, 2*time.Second)
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("WaitForProcessExit(0) took too long: %v", time.Since(start))
	}

	if runtime.GOOS == "windows" {
		return
	}

	// Spawn a short-lived subprocess and verify WaitForProcessExit waits until it exits.
	cmd := exec.Command("sh", "-c", "sleep 0.2")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper process failed: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	t0 := time.Now()
	WaitForProcessExit(cmd.Process.Pid, 3*time.Second)
	elapsed := time.Since(t0)
	<-done

	if elapsed < 150*time.Millisecond {
		t.Fatalf("WaitForProcessExit returned too early (%v) before process exited", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("WaitForProcessExit took too long: %v", elapsed)
	}
}
