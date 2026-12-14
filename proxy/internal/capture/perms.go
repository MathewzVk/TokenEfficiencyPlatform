package capture

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// insideGitRepo reports whether dir or any parent contains a .git entry. Recordings contain source code and secrets and
// must not be committed by accident.
func insideGitRepo(dir string) bool {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

// aclLooksPrivate checks `icacls <dir>` output (Windows): the directory must not grant access to broad groups.
func aclLooksPrivate(icaclsOutput string) bool {
	lower := strings.ToLower(icaclsOutput)
	for _, broad := range []string{"everyone:", "builtin\\users:", "nt authority\\authenticated users:", "\\domain users:"} {
		if strings.Contains(lower, broad) {
			return false
		}
	}
	return true
}

var errNotPrivate = errors.New("capture directory is accessible to other users")
