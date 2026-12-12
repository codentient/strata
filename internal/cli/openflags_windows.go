//go:build windows

package cli

// openNoFollow is 0 on Windows: the platform has no no-follow open flag.
// WHY: symlink/junction creation on Windows is privileged
// (SeCreateSymbolicLink), and an attacker who can write the directory can
// already tamper with the target file directly — the marginal protection
// O_NOFOLLOW gives on unix is near-zero here. Accepted, documented gap
// (design.md decision 8).
const openNoFollow = 0
