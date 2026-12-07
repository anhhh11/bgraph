package pathx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/qxbao/bgraph/internal/pathx/pathxtest"
)

func TestRealResolvesMissingTailThroughLinkedAncestor(t *testing.T) {
	real, link := pathxtest.LinkedDir(t)
	if err := os.Mkdir(filepath.Join(real, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{filepath.Join(link, "sub"), filepath.Join(real, "sub")},
		{filepath.Join(link, "sub", "missing", "x.dll"), filepath.Join(real, "sub", "missing", "x.dll")},
		{filepath.Join(link, "a", "..", "sub"), filepath.Join(real, "sub")},
		{"rel/path", filepath.Join("rel", "path")},
	} {
		if got := Real(tc.in); got != tc.want {
			t.Errorf("Real(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// A file used as a directory prefix does not exist either: the file is resolved, the tail kept.
	f := filepath.Join(real, "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := Real(filepath.Join(link, "file", "x")), filepath.Join(f, "x"); got != want {
		t.Errorf("Real through a file = %q, want %q", got, want)
	}
}
