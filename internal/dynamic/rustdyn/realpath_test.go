package rustdyn

import (
	"path/filepath"
	"testing"

	"github.com/qxbao/bgraph/internal/pathx/pathxtest"
)

// cargo reports paths as its working directory spelled them; one through a symlinked directory (macOS /var →
// /private/var) or a Windows 8.3 short name is rewritten to the repository root's spelling, also when it does not exist.
func TestRepoRootsCanonThroughSymlink(t *testing.T) {
	real, link := pathxtest.LinkedDir(t)
	r := newRepoRoots(real)
	if got, want := r.canon(filepath.Join(link, "src", "lib.rs")), slash(filepath.Join(real, "src", "lib.rs")); got != want {
		t.Errorf("canon through symlink = %q, want %q", got, want)
	}
	if got := r.canon(""); got != "" {
		t.Errorf("canon(\"\") = %q", got)
	}
	outside := filepath.Join(filepath.Dir(real), "other", "x.rs")
	if got := r.canon(outside); got != slash(outside) {
		t.Errorf("canon outside = %q, want unchanged", got)
	}
	m := &mapper{root: r.root, real: r.real}
	if got := m.rel(filepath.ToSlash(filepath.Join(link, "src", "lib.rs"))); got != "src/lib.rs" {
		t.Errorf("mapper.rel through symlink = %q", got)
	}
}
