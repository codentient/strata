//go:build !windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// acquireApplyLock takes the exclusive lock for (dir, target) without
// waiting — a held lock is reported, not waited out.
func acquireApplyLock(dir, target string) (*applyLock, error) {
	p := applyLockPath(dir, target)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open apply lock %s: %w", p, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("apply already in flight for target %q", target)
		}
		return nil, fmt.Errorf("cannot lock %s: %w", p, err)
	}
	return &applyLock{f: f}, nil
}

func (l *applyLock) release() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}
