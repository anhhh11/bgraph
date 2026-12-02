package bgraph

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

// excludeRepo: a Go service beside a vendored upstream tree (a CMake project with a test, a PHP file loading a computed path, a Node
// helper that an analyzed test imports).
func excludeRepo(t *testing.T, toml string) string {
	files := map[string]string{
		"app/go.mod":                 "module example.com/app\n\ngo 1.22\n",
		"app/svc/svc.go":             "package svc\n\nfunc F() int { return 1 }\n",
		"app/svc/svc_test.go":        "package svc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { _ = F() }\n",
		"web/package.json":           `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`,
		"web/a.test.js":              "const u = require('../upstream/lib/util.js')\nconsole.log(u)\n",
		"upstream/lib/util.js":       "module.exports = 1\n",
		"upstream/CMakeLists.txt":    "cmake_minimum_required(VERSION 3.10)\nproject(up C)\nenable_testing()\nadd_executable(t t.c)\nadd_test(NAME t COMMAND t)\n",
		"upstream/t.c":               "int main(void) { return 0; }\n",
		"upstream/php/composer.json": `{"name":"up/php"}`,
		"upstream/php/loader.php":    "<?php\ninclude $name . '.php';\n",
		"upstream/php/tests/ATest.php": `<?php
class ATest extends \PHPUnit\Framework\TestCase { function testA() { require __DIR__ . '/../loader.php'; } }
`,
	}
	if toml != "" {
		files["bgraph.toml"] = toml
	}
	return testRepo(t, files)
}

func selectWorktree(t *testing.T, root string, edit map[string]string) Selection {
	t.Helper()
	for rel, c := range edit {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	sel, err := ix.Select(context.Background(), Change{Base: "HEAD", Worktree: true})
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

func unitIDs(sel Selection) []string {
	var out []string
	for _, u := range sel.Tests {
		out = append(out, u.Unit)
	}
	slices.Sort(out)
	return out
}

func TestIndexExcludeVendoredTree(t *testing.T) {
	const toml = "[index]\nexclude = [\"upstream/**\"]\nreason = \"vendored upstream; its suites are not run here\"\n"
	svcChange := map[string]string{"app/svc/svc.go": "package svc\n\nfunc F() int { return 2 }\n"}

	// Without the exclusion the vendored tree adds its own units and widenings to an unrelated change.
	before := selectWorktree(t, excludeRepo(t, ""), svcChange)
	if ids := unitIDs(before); !slices.Contains(ids, "go:app/svc") || len(ids) < 2 {
		t.Fatalf("baseline: want go:app/svc plus vendored units, got %v (%+v)", ids, before.Widening)
	}

	after := selectWorktree(t, excludeRepo(t, toml), svcChange)
	if ids := unitIDs(after); !slices.Equal(ids, []string{"go:app/svc"}) || after.Scope != model.TierGraph {
		t.Fatalf("excluded: want [go:app/svc] at graph, got %v %s (%+v)", ids, after.Scope, after.Widening)
	}
	for _, w := range after.Widening {
		if strings.HasPrefix(w.Path, "upstream/") {
			t.Errorf("widening from an excluded file: %+v", w)
		}
	}

	// An excluded file that an analyzed test imports still reaches that test.
	reach := selectWorktree(t, excludeRepo(t, toml), map[string]string{"upstream/lib/util.js": "module.exports = 2\n"})
	if ids := unitIDs(reach); !slices.Equal(ids, []string{"web/a.test.js"}) {
		t.Fatalf("imported excluded file: want [web/a.test.js], got %v %s (%+v)", ids, reach.Scope, reach.Widening)
	}

	// An excluded file nothing analyzed depends on selects nothing, manifests and global inputs included.
	none := selectWorktree(t, excludeRepo(t, toml), map[string]string{
		"upstream/t.c":               "int main(void) { return 1; }\n",
		"upstream/CMakeLists.txt":    "cmake_minimum_required(VERSION 3.11)\n",
		"upstream/php/composer.json": `{"name":"up/php2"}`,
		"upstream/Dockerfile":        "FROM scratch\n",
	})
	if none.Scope != model.TierNone || len(none.Tests) > 0 || len(none.Widening) > 0 {
		t.Fatalf("unreferenced excluded files: want none, got %s %v %+v", none.Scope, unitIDs(none), none.Widening)
	}
}
