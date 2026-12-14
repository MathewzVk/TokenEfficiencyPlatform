//go:build windows

package capture

import (
	"fmt"
	"os/exec"
	"os/user"
)

// secureDir removes inherited permissions, grants access only to the current user and SYSTEM, then verifies the ACL
// with icacls. If it cannot be verified, capture refuses to start.
func secureDir(dir string) error {
	u, err := user.Current()
	if err != nil {
		return fmt.Errorf("cannot determine the current user: %w", err)
	}
	grant := exec.Command("icacls", dir, "/inheritance:r", "/grant:r", u.Username+":(OI)(CI)F", "/grant:r", "SYSTEM:(OI)(CI)F")
	if out, err := grant.CombinedOutput(); err != nil {
		return fmt.Errorf("icacls failed to restrict %s: %v: %s", dir, err, out)
	}
	out, err := exec.Command("icacls", dir).CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls could not verify %s: %w", dir, err)
	}
	if !aclLooksPrivate(string(out)) {
		return errNotPrivate
	}
	return nil
}
