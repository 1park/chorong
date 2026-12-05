package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("CHORONG_SERVICE_TEST_LOCK") == "1" {
		holdTestLockChild()
		return
	}
	os.Exit(m.Run())
}

func holdTestLockChild() {
	lock, err := AcquireLock(os.Getenv("CHORONG_SERVICE_TEST_LOCK_PATH"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = lock.Close() }()
	fmt.Println("locked")
	_ = os.Stdout.Sync()
	for {
		time.Sleep(time.Hour)
	}
}

func startLockChild(t *testing.T, lockPath string) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // G204: re-exec test binary
	cmd.Env = append(os.Environ(),
		"CHORONG_SERVICE_TEST_LOCK=1",
		"CHORONG_SERVICE_TEST_LOCK_PATH="+lockPath,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if _, err := stdout.Read(buf); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	return cmd.Process.Pid, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func TestAcquireLockRecordsPIDAndBlocksInProcess(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "nested", "tool.lock")

	lock, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock() error = %v", err)
	}
	if lock.Path() != lockPath {
		t.Fatalf("Path() = %q, want %q", lock.Path(), lockPath)
	}

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("lock PID = %q, want %d", got, os.Getpid())
	}

	// Second acquisition in same process returns AlreadyRunningError with PID and path.
	_, err = AcquireLock(lockPath)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second AcquireLock() = %v, want ErrAlreadyRunning", err)
	}
	var runningErr *AlreadyRunningError
	if !errors.As(err, &runningErr) {
		t.Fatalf("second AcquireLock() error type = %T, want *AlreadyRunningError", err)
	}
	if runningErr.PID != os.Getpid() || runningErr.Path != lockPath {
		t.Fatalf("AlreadyRunningError = %+v, want PID=%d Path=%q", runningErr, os.Getpid(), lockPath)
	}

	// InspectLock reports held with current PID while held in-process.
	pid, held, err := InspectLock(lockPath)
	if err != nil || !held || pid != os.Getpid() {
		t.Fatalf("InspectLock(held) = (%d, %v, %v), want (%d, true, nil)", pid, held, err, os.Getpid())
	}

	// Close is idempotent and releases the lock for reacquisition.
	if err := lock.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("second Close() = %v", err)
	}

	pid, held, err = InspectLock(lockPath)
	if err != nil || held || pid != 0 {
		t.Fatalf("InspectLock(released) = (%d, %v, %v), want (0, false, nil)", pid, held, err)
	}

	lock2, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("re-acquire after Close() = %v", err)
	}
	if err := lock2.Close(); err != nil {
		t.Fatalf("lock2.Close() = %v", err)
	}
}

func TestAcquireLockAndInspectAcrossProcesses(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "daemon.lock")

	// Missing lock file reports not held.
	pid, held, err := InspectLock(lockPath)
	if err != nil || held || pid != 0 {
		t.Fatalf("InspectLock(missing) = (%d, %v, %v), want (0, false, nil)", pid, held, err)
	}

	childPID, stop := startLockChild(t, lockPath)

	pid, held, err = InspectLock(lockPath)
	if err != nil || !held || pid != childPID {
		stop()
		t.Fatalf("InspectLock(child) = (%d, %v, %v), want (%d, true, nil)", pid, held, err, childPID)
	}

	_, err = AcquireLock(lockPath)
	if !errors.Is(err, ErrAlreadyRunning) {
		stop()
		t.Fatalf("AcquireLock(while child holds) = %v, want ErrAlreadyRunning", err)
	}
	var runningErr *AlreadyRunningError
	if !errors.As(err, &runningErr) || runningErr.PID != childPID || runningErr.Path != lockPath {
		stop()
		t.Fatalf("AlreadyRunningError = %+v (err=%v), want PID=%d Path=%q", runningErr, err, childPID, lockPath)
	}

	// Killing the holder releases the kernel flock automatically.
	stop()

	lock, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock(after child exit) = %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
}

func TestAcquireLockEmptyPath(t *testing.T) {
	if _, err := AcquireLock(""); err == nil {
		t.Fatal("AcquireLock(\"\") succeeded, want error")
	}
	if _, _, err := InspectLock("  "); err == nil {
		t.Fatal("InspectLock(\"  \") succeeded, want error")
	}
}
