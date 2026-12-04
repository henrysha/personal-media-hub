//go:build unix

package sync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var (
	// ErrUnsafePath indicates a binary or collector script failed ownership, permission,
	// file-type, or symlink-containment checks.
	ErrUnsafePath = errors.New("unsafe executable or script path")
)

func checkOwnerAndMode(path string, info os.FileInfo, requireExec bool) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrUnsafePath, path)
	}
	perm := info.Mode().Perm()
	if perm&0o022 != 0 {
		return fmt.Errorf("%w: %s has group/world write permissions (%04o)", ErrUnsafePath, path, perm)
	}
	if requireExec && perm&0o111 == 0 {
		return fmt.Errorf("%w: %s is not executable (%04o)", ErrUnsafePath, path, perm)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%w: unable to inspect owner of %s", ErrUnsafePath, path)
	}
	euid := os.Geteuid()
	if st.Uid != 0 && int(st.Uid) != euid {
		return fmt.Errorf("%w: %s is owned by uid %d (expected root or %d)", ErrUnsafePath, path, st.Uid, euid)
	}
	return nil
}

// verifyExecutableFile verifies that path resolves to a regular executable file owned by
// the running UID (or root) with no group/world write permissions (mode & 0o022 == 0).
func verifyExecutableFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%w: executable path is empty", ErrUnsafePath)
	}

	linfo, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("%w: stat executable %s: %v", ErrUnsafePath, path, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		// Verify the symlink itself is owned by root or current user before following.
		if st, ok := linfo.Sys().(*syscall.Stat_t); !ok || (st.Uid != 0 && int(st.Uid) != os.Geteuid()) {
			return "", fmt.Errorf("%w: symlink %s has untrusted owner", ErrUnsafePath, path)
		}
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%w: resolve executable %s: %v", ErrUnsafePath, path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: stat resolved executable %s: %v", ErrUnsafePath, resolved, err)
	}
	if err := checkOwnerAndMode(resolved, info, true); err != nil {
		return "", err
	}
	return resolved, nil
}

// verifyScriptFile verifies that relPath inside collectorsRoot resolves strictly inside
// collectorsRoot, is a regular file (rejecting symlinks), is owned by the running UID
// (or root), and has no group/world write permissions (mode & 0o022 == 0).
func verifyScriptFile(collectorsRoot, relPath string) (string, error) {
	if strings.TrimSpace(collectorsRoot) == "" {
		return "", fmt.Errorf("%w: collectors root is empty", ErrUnsafePath)
	}
	absRoot, err := filepath.Abs(collectorsRoot)
	if err != nil {
		return "", fmt.Errorf("%w: resolve collectors root: %v", ErrUnsafePath, err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("%w: evaluate collectors root %s: %v", ErrUnsafePath, absRoot, err)
	}

	joined := filepath.Join(resolvedRoot, filepath.FromSlash(relPath))
	linfo, err := os.Lstat(joined)
	if err != nil {
		return "", fmt.Errorf("%w: stat collector script %s: %v", ErrUnsafePath, joined, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: collector script %s must not be a symlink", ErrUnsafePath, joined)
	}

	resolvedScript, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", fmt.Errorf("%w: resolve collector script %s: %v", ErrUnsafePath, joined, err)
	}
	relCheck, err := filepath.Rel(resolvedRoot, resolvedScript)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("%w: collector script %s escapes collectors root %s", ErrUnsafePath, resolvedScript, resolvedRoot)
	}

	if err := checkOwnerAndMode(resolvedScript, linfo, false); err != nil {
		return "", err
	}
	return resolvedScript, nil
}
