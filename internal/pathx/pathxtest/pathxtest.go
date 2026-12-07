// Package pathxtest builds directories reached through another spelling, for tests of path canonicalization.
package pathxtest

import (
	"os"
	"path/filepath"
	"testing"
)

// LinkedDir returns a new empty directory in canonical form and a symlink to it. The test is skipped when symlinks
// cannot be made (Windows without the privilege; a directory junction is no substitute: Go does not resolve junctions
// as symlinks).
func LinkedDir(t *testing.T) (real, link string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link = filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	return real, link
}
