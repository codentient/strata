//go:build windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// acquireApplyLock takes the exclusive lock for (dir, target) without
// waiting — a held lock is reported, not waited out. Windows has no flock;
// the lock is an exclusive-share CreateFile handle (share mode 0): a second
// opener fails with ERROR_SHARING_VIOLATION, and the handle is released by
// Close or by process exit — the same no-stale-lock property as flock.
func acquireApplyLock(dir, target string) (*applyLock, error) {
	p := applyLockPath(dir, target)
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return nil, fmt.Errorf("cannot open apply lock %s: %w", p, err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_ALWAYS, 0, 0)
	if err != nil {
		// ERROR_SHARING_VIOLATION (32; the constant is not exported by the
		// stdlib syscall package): another process holds the lock file with
		// an incompatible share mode — the apply-is-in-flight case.
		if errors.Is(err, syscall.Errno(32)) {
			return nil, fmt.Errorf("apply already in flight for target %q", target)
		}
		return nil, fmt.Errorf("cannot open apply lock %s: %w", p, err)
	}
	return &applyLock{f: os.NewFile(uintptr(h), p)}, nil
}

func (l *applyLock) release() {
	_ = l.f.Close()
}
