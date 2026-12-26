package relaytest

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// WantGone fails the test unless the process whose number is in file ends. It
// waits far longer than a kill takes, and the process must be one that would run
// longer still.
func WantGone(t testing.TB, file string) {
	t.Helper()
	written, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the process never began: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(written)))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	for deadline := time.Now().Add(30 * time.Second); !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH); {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("process %d is still running", pid)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
