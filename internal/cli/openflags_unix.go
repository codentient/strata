//go:build !windows

package cli

import "syscall"

// openNoFollow is the no-follow open flag: opening a symlink fails (ELOOP)
// instead of following it to an unrelated file.
const openNoFollow = syscall.O_NOFOLLOW
