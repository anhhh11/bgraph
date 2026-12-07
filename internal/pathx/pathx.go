// Package pathx canonicalizes absolute paths that reach the repository through another spelling of its root.
//
// git reports the repository root in canonical form (symlinks resolved; long names on Windows), while tools, test
// reports and coverage files report paths the way their process saw them: through a symlinked directory (macOS
// /var → /private/var, a symlinked checkout) or a Windows 8.3 short name (C:\Users\RUNNER~1). Comparing the two
// spellings textually puts in-repo files outside the repository.
package pathx

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Real returns the absolute path p with symlinks resolved and, on Windows, 8.3 short names expanded. When p does not
// exist (a build output removed since, a file of another run) its longest existing ancestor is resolved and the rest
// is appended. A relative p, or one no ancestor of which resolves, is returned cleaned.
func Real(p string) string {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return p
	}
	var rest []string
	for cur := p; ; {
		if ev, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				ev = filepath.Join(ev, rest[i])
			}
			return ev
		} else if !os.IsNotExist(err) && !isNotDir(err) {
			return p
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = append(rest, filepath.Base(cur))
		cur = parent
	}
}

// isNotDir reports a lookup through a non-directory (a file used as a path prefix): the path does not exist either.
func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }
