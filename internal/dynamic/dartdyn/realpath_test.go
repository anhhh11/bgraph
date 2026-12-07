package dartdyn

import (
	"path/filepath"
	"testing"

	"github.com/qxbao/bgraph/internal/pathx/pathxtest"
)

// A coverage path spelled through a symlinked directory (macOS /var → /private/var) or a Windows 8.3 short name is in
// the repository, also when the file no longer exists (a generated file deleted since): it must not be dropped as outside.
func TestRepoRelThroughSymlinkMissingFile(t *testing.T) {
	real, link := pathxtest.LinkedDir(t)
	for _, root := range []string{real, link} {
		for _, p := range []string{filepath.Join(link, "lib", "gen.dart"), fileURI(filepath.Join(link, "lib", "gen.dart")), filepath.Join(real, "lib", "gen.dart")} {
			if got := RepoRel(root, p); got != "lib/gen.dart" {
				t.Errorf("RepoRel(%q, %q) = %q, want lib/gen.dart", root, p, got)
			}
		}
	}
	if got := RepoRel(real, filepath.Join(filepath.Dir(real), "other", "x.dart")); got != "" {
		t.Errorf("outside path mapped to %q", got)
	}
}
