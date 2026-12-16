package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"github.com/chorong-sh/chorong/agentbus/internal/sandbox"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
	"golang.org/x/sys/unix"
)

// ErrAlreadyRunning means another daemon holds the state directory and
// answers on the socket. The process should exit 0.
var ErrAlreadyRunning = errors.New("agentbusd is already running")

// lockDaemon takes an exclusive non-blocking flock on daemon.lock and
// holds it until the returned function runs. The lock is taken before
// any socket or state file is opened. A held lock with a daemon that
// answers is ErrAlreadyRunning; a held lock with no answer is a loud error.
func lockDaemon(dirs paths.Dirs) (func(), error) {
	if err := os.MkdirAll(dirs.StateDir, 0o755); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	lock, err := pkgservice.AcquireLock(filepath.Join(dirs.StateDir, "daemon.lock"))
	if err != nil {
		if errors.Is(err, pkgservice.ErrAlreadyRunning) {
			return nil, lockHeld(dirs)
		}
		return nil, fmt.Errorf("open daemon lock: %w", err)
	}
	return func() {
		_ = lock.Close()
	}, nil
}

func lockHeld(dirs paths.Dirs) error {
	path := filepath.Join(dirs.StateDir, "daemon.lock")
	live, isDaemon, _, probeErr := probeStatus(dirs.SocketPath)
	if live && isDaemon {
		return fmt.Errorf("%w", ErrAlreadyRunning)
	}
	if sandbox.IsSocketPermissionError(probeErr) {
		return fmt.Errorf("daemon lock %s is held, and probing %s was denied: %w", path, dirs.SocketPath, probeErr)
	}
	if pid := readPIDFile(path); pid > 0 {
		return fmt.Errorf("daemon lock %s is held (pid %d), but no daemon answers on %s", path, pid, dirs.SocketPath)
	}
	return fmt.Errorf("daemon lock %s is held, but no daemon answers on %s", path, dirs.SocketPath)
}

// InstanceStatus describes the current local daemon lock and socket state.
type InstanceStatus struct {
	Running  bool   `json:"running"`
	LockHeld bool   `json:"lock_held"`
	PID      int    `json:"pid,omitempty"`
	Revision string `json:"revision,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// CheckInstance inspects daemon.lock and dirs.SocketPath without modifying
// either. It must not be called from a process that already holds daemon.lock.
func CheckInstance(dirs paths.Dirs) (InstanceStatus, error) {
	pid, held, lockErr := LockHolder(dirs.StateDir)
	if lockErr != nil {
		return InstanceStatus{}, lockErr
	}
	live, isDaemon, rev, probeErr := probeStatus(dirs.SocketPath)
	if isDaemon {
		if pid == 0 {
			pid = readPIDFile(filepath.Join(dirs.StateDir, "daemon.pid"))
		}
		return InstanceStatus{
			Running:  true,
			LockHeld: held,
			PID:      pid,
			Revision: rev,
			Detail:   "running",
		}, nil
	}
	if probeErr != nil && !isStaleSocketError(probeErr) {
		err := fmt.Errorf("probe socket %s: %w", dirs.SocketPath, probeErr)
		if sandbox.IsSocketPermissionError(probeErr) {
			err = fmt.Errorf("probe socket %s: %w (sandbox? cannot access daemon socket)", dirs.SocketPath, probeErr)
		}
		return InstanceStatus{
			Running:  false,
			LockHeld: held,
			PID:      pid,
			Detail:   err.Error(),
		}, err
	}
	if held {
		path := filepath.Join(dirs.StateDir, "daemon.lock")
		msg := fmt.Sprintf("daemon lock %s is held, but no daemon answers on %s", path, dirs.SocketPath)
		if pid > 0 {
			msg = fmt.Sprintf("daemon lock %s is held (pid %d), but no daemon answers on %s", path, pid, dirs.SocketPath)
		}
		return InstanceStatus{
			Running:  false,
			LockHeld: true,
			PID:      pid,
			Detail:   msg,
		}, errors.New(msg)
	}
	if live {
		msg := fmt.Sprintf("socket %s is in use", dirs.SocketPath)
		return InstanceStatus{
			Running:  false,
			LockHeld: false,
			Detail:   msg,
		}, errors.New(msg)
	}
	return InstanceStatus{
		Running:  false,
		LockHeld: false,
		Detail:   "stopped",
	}, nil
}

func readPIDFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// LockHolder reports the pid recorded in the state dir's daemon lock.
// held is false when the lock file is missing or unlocked.
func LockHolder(stateDir string) (pid int, held bool, err error) {
	pid, held, err = pkgservice.InspectLock(filepath.Join(stateDir, "daemon.lock"))
	if err != nil {
		return 0, false, fmt.Errorf("inspect daemon lock: %w", err)
	}
	return pid, held, nil
}

// inode is the identity of a bound socket. A later bind at the same
// path gets a new one.
type inode struct{ dev, ino uint64 }

type socketFile struct {
	ln   *net.UnixListener
	path string
	id   inode
}

func (s socketFile) close() {
	if s.ln != nil {
		_ = s.ln.Close()
	}
	if s.path == "" {
		return
	}
	// Unlink only the inode this process bound. Close must not remove a
	// path another daemon has since rebound; SetUnlinkOnClose is off.
	ok, err := sameSocket(s.path, s.id)
	if err == nil && ok {
		_ = os.Remove(s.path)
	}
}

// listen binds path. A stale socket file is removed. A live listener is
// left in place: a daemon that answers is ErrAlreadyRunning, and any
// other listener is a loud error.
func listen(path string) (socketFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return socketFile{}, fmt.Errorf("create socket dir: %w", err)
	}
	if err := refuseLive(path); err != nil {
		return socketFile{}, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return socketFile{}, fmt.Errorf("remove stale socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return socketFile{}, fmt.Errorf("listen on %s: %w", path, err)
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		_ = ln.Close()
		return socketFile{}, fmt.Errorf("listen on %s: not a unix socket", path)
	}
	ul.SetUnlinkOnClose(false)
	id, err := socketIdentity(path)
	if err != nil {
		_ = ul.Close()
		_ = os.Remove(path)
		return socketFile{}, fmt.Errorf("stat socket: %w", err)
	}
	return socketFile{ln: ul, path: path, id: id}, nil
}

func refuseLive(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat socket: %w", err)
	}
	live, daemon, _, err := probeStatus(path)
	if err != nil {
		if isStaleSocketError(err) {
			return nil
		}
		if sandbox.IsSocketPermissionError(err) {
			return fmt.Errorf("probe socket %s: %w (sandbox? refusing to replace socket)", path, err)
		}
		return fmt.Errorf("probe socket %s: %w", path, err)
	}
	if !live {
		return nil
	}
	if daemon {
		return fmt.Errorf("%w", ErrAlreadyRunning)
	}
	return fmt.Errorf("socket %s is in use", path)
}

// isStaleSocketError reports whether a unix dial failure proves no live
// listener is bound to the path (missing, refused, or non-socket file).
// Permission denials (EPERM / EACCES) and other errors are never stale.
func isStaleSocketError(err error) bool {
	return errors.Is(err, unix.ENOENT) ||
		errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, unix.ECONNREFUSED) ||
		errors.Is(err, unix.ENOTSOCK)
}

// dialSocket dials a daemon unix socket for liveness probing. Tests replace it.
var dialSocket = func(path string) (net.Conn, error) {
	return net.DialTimeout("unix", path, 200*time.Millisecond)
}

func probeStatus(path string) (live, daemon bool, revision string, err error) {
	conn, dialErr := dialSocket(path)
	if dialErr != nil {
		return false, false, "", dialErr
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(200 * time.Millisecond))
	if err := json.NewEncoder(conn).Encode(Request{Op: "ping"}); err != nil {
		return true, false, "", nil
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil || !resp.OK {
		return true, false, "", nil
	}
	return true, true, resp.Revision, nil
}

func socketIdentity(path string) (inode, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return inode{}, fmt.Errorf("stat %s: %w", path, os.ErrNotExist)
		}
		return inode{}, fmt.Errorf("stat %s: %w", path, err)
	}
	return statInode(st), nil
}

func sameSocket(path string, id inode) (bool, error) {
	got, err := socketIdentity(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return got == id, nil
}

// removePIDFile removes path only when it still names pid. A daemon
// that lost the pid file must not delete the one a later daemon wrote.
func removePIDFile(path string, pid int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	got, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || got != pid {
		return
	}
	_ = os.Remove(path)
}

// watchSockets exits by calling lost when a bound socket's inode is no
// longer the one this process listens on. A stat error is not that.
func watchSockets(ctx context.Context, socks []socketFile, ticks <-chan time.Time, lost func()) {
	if ticks == nil {
		<-ctx.Done()
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			for _, sock := range socks {
				ok, err := sameSocket(sock.path, sock.id)
				if err != nil || ok {
					continue
				}
				lost()
				return
			}
		}
	}
}
