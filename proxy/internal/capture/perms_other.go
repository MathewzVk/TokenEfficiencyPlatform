//go:build !windows

package capture

import (
	"fmt"
	"os"
)

// secureDir restricts dir to the current user (0700) and verifies it.
func secureDir(dir string) error {
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("cannot restrict permissions of %s: %w", dir, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errNotPrivate
	}
	return nil
}
