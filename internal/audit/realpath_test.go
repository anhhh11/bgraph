package audit

import (
	"path/filepath"
	"testing"

	"github.com/qxbao/bgraph/internal/pathx/pathxtest"
)

// A report path spelled through a symlinked directory (macOS /var → /private/var) still maps against the canonical root
// git reports, also when the file no longer exists.
func TestMapperRootThroughSymlink(t *testing.T) {
	real, link := pathxtest.LinkedDir(t)
	m := &Mapper{Root: real, Known: []string{"tests/a_test.go"}}
	if got, out := m.Map([]string{filepath.ToSlash(filepath.Join(link, "tests", "a_test.go"))}); got != "tests/a_test.go" || out != Mapped {
		t.Fatalf("Map through symlink = %q, %v", got, out)
	}
}
