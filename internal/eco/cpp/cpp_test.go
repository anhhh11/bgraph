package cpp

import (
	"context"
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/golang"
	"github.com/qxbao/bgraph/internal/eco/python"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

func analyze(t *testing.T, files map[string]string) *eco.Analysis {
	t.Helper()
	a, err := (&Eco{}).Analyze(context.Background(), tree.NewMapTree(files), nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func hasEdge(a *eco.Analysis, from, to string) bool {
	for _, e := range a.Edges {
		if e.From == from && e.To == to {
			return true
		}
	}
	return false
}

func unresolvedOn(a *eco.Analysis, file string) []model.Unresolved {
	var out []model.Unresolved
	for _, u := range a.Unresolved {
		if u.File == file {
			out = append(out, u)
		}
	}
	return out
}

const rootCMake = `cmake_minimum_required(VERSION 3.20)
project(p C)
enable_testing()
add_library(core STATIC core.c)
add_subdirectory(src)
add_executable(t t.c)
target_link_libraries(t core)
add_test(NAME t COMMAND t)
`

// A target_sources entry from another directory names an existing file under
// one of CMake's two readings; the project stays analyzable.
func TestTargetSourcesFromAnotherDirectory(t *testing.T) {
	for _, tc := range []struct{ name, file string }{
		{"caller directory", "src/extra.c"},
		{"declaring directory", "extra.c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := analyze(t, map[string]string{
				"CMakeLists.txt":     rootCMake,
				"src/CMakeLists.txt": "target_sources(core PRIVATE extra.c)\n",
				"core.c":             "int core(void) { return 0; }\n",
				"t.c":                "int main(void) { return 0; }\n",
				tc.file:              "int extra(void) { return 1; }\n",
			})
			for _, u := range a.Unresolved {
				if u.Class == model.UnresolvedDynamic {
					t.Fatalf("project is opaque: %+v", u)
				}
			}
			if len(a.Tests) != 1 || a.Tests[0].Whole || a.Tests[0].Package != "t" {
				t.Fatalf("tests = %+v, want the named test t", a.Tests)
			}
			p := &project{system: CMake, dir: "."}
			if !hasEdge(a, p.node("target", "core"), tc.file) {
				t.Fatalf("no edge from core to %s: %+v", tc.file, a.Edges)
			}
		})
	}
	a := analyze(t, map[string]string{
		"CMakeLists.txt":     rootCMake,
		"src/CMakeLists.txt": "target_sources(core PRIVATE missing.c)\n",
		"core.c":             "int core(void) { return 0; }\n",
		"t.c":                "int main(void) { return 0; }\n",
	})
	if len(a.Tests) != 1 || !a.Tests[0].Whole {
		t.Fatalf("a missing source must make the project opaque: %+v", a.Tests)
	}
}

func TestSystemIncludeDoesNotMatchUnrelatedFile(t *testing.T) {
	a := analyze(t, map[string]string{
		"CMakeLists.txt": "project(p CXX)\nenable_testing()\nadd_executable(t main.cpp)\nadd_test(NAME t COMMAND t)\n",
		"main.cpp":       "#include <version>\n#include <vector>\n#include \"list.def\"\n#include \"Table.DEF\"\nint main() {}\n",
		"VERSION":        "1.0.0\n",
		"vector":         "not a header\n",
		"list.def":       "X(a)\n",
		"table.def":      "unrelated spelling\n",
	})
	for _, f := range []string{"VERSION", "vector", "table.def"} {
		if hasEdge(a, "main.cpp", f) || len(unresolvedOn(a, f)) != 0 {
			t.Errorf("%s must not be linked to main.cpp", f)
		}
	}
	if !hasEdge(a, "main.cpp", "list.def") || len(unresolvedOn(a, "list.def")) == 0 {
		t.Errorf("a quoted nonstandard include must still be linked and uncertain")
	}
}

func TestMultiSegmentIncludeSuffixIsolation(t *testing.T) {
	a := analyze(t, map[string]string{
		"CMakeLists.txt": "project(p CXX)\nenable_testing()\nadd_executable(t app/main.cpp)\nadd_test(NAME t COMMAND t)\n",
		"app/main.cpp": `#include "foo/config.h"
#include <pkg/sub/types.h>
#include "foo//./Mixed.H"
#include "foo/list.def"
#include "util.h"
int main() {}
`,
		"libs/foo/config.h":               "#define A 1\n",
		"include/foo/config.h":            "#define B 1\n",
		"foo/config.h":                    "#define C 1\n",
		"bar/config.h":                    "#define BAD1 1\n",
		"myfoo/config.h":                  "#define BAD2 1\n",
		"config.h":                        "#define BAD3 1\n",
		"third_party/inc/pkg/sub/types.h": "typedef int T;\n",
		"other/sub/types.h":               "typedef int BADT;\n",
		"types.h":                         "typedef int BADT2;\n",
		"libs/foo/mixed.h":                "#define M 1\n",
		"bar/mixed.h":                     "#define BADM 1\n",
		"libs/foo/list.def":               "X(a)\n",
		"libs/foo/LIST.DEF":               "X(b)\n",
		"bar/list.def":                    "X(c)\n",
		"libs/a/util.h":                   "#define U1 1\n",
		"libs/b/util.h":                   "#define U2 1\n",
	})
	wantEdges := []string{
		"libs/foo/config.h",
		"include/foo/config.h",
		"foo/config.h",
		"third_party/inc/pkg/sub/types.h",
		"libs/foo/mixed.h",
		"libs/foo/list.def",
		"libs/a/util.h",
		"libs/b/util.h",
	}
	for _, want := range wantEdges {
		if !hasEdge(a, "app/main.cpp", want) {
			t.Errorf("expected include edge app/main.cpp -> %s", want)
		}
	}
	unwantedEdges := []string{
		"bar/config.h",
		"myfoo/config.h",
		"config.h",
		"other/sub/types.h",
		"types.h",
		"bar/mixed.h",
		"libs/foo/LIST.DEF",
		"bar/list.def",
	}
	for _, bad := range unwantedEdges {
		if hasEdge(a, "app/main.cpp", bad) {
			t.Errorf("unexpected false include edge app/main.cpp -> %s", bad)
		}
	}
}

func TestRelativeIncludeResolutionAndFallback(t *testing.T) {
	a := analyze(t, map[string]string{
		"CMakeLists.txt": "project(p CXX)\nenable_testing()\nadd_executable(t app/src/main.cpp app/src/next.cpp)\nadd_test(NAME t COMMAND t)\n",
		"app/src/main.cpp": `#include "../shared/types.h"
#include "../common/defs.h"
#include "../mixed/hdr.h"
#include "./local.h"
#include "sub/../extra/item.h"
#include "..//norm/val.h"
int main() {}
`,
		"app/src/next.cpp": `#include_next "../shared/types.h"
#include <../shared/types.h>
`,
		"app/shared/types.h":   "typedef int T;\n",
		"other/shared/types.h": "typedef int OTHER;\n",
		"other/types.h":        "typedef int OTHER2;\n",
		"vendor/common/defs.h": "#define D 1\n",
		"other/defs.h":         "#define BADD 1\n",
		"app/mixed/Hdr.h":      "#define MH 1\n",
		"vendor/mixed/hdr.h":   "#define VH 1\n",
		"other/hdr.h":          "#define BADH 1\n",
		"app/src/local.h":      "#define L 1\n",
		"other/local.h":        "#define BADL 1\n",
		"app/src/extra/item.h": "#define I1 1\n",
		"vendor/extra/item.h":  "#define I2 1\n",
		"other/item.h":         "#define BADI 1\n",
		"vendor/norm/val.h":    "#define V 1\n",
		"other/val.h":          "#define BADV 1\n",
	})
	// Exact relative "../shared/types.h" and "./local.h" stay pinned to exact relative file.
	for _, want := range []string{
		"app/shared/types.h",
		"vendor/common/defs.h",
		"app/mixed/Hdr.h",
		"vendor/mixed/hdr.h",
		"app/src/local.h",
		"app/src/extra/item.h",
		"vendor/extra/item.h",
		"vendor/norm/val.h",
	} {
		if !hasEdge(a, "app/src/main.cpp", want) {
			t.Errorf("expected edge app/src/main.cpp -> %s", want)
		}
	}
	for _, bad := range []string{
		"other/shared/types.h",
		"other/types.h",
		"other/defs.h",
		"other/hdr.h",
		"other/local.h",
		"other/item.h",
		"other/val.h",
	} {
		if hasEdge(a, "app/src/main.cpp", bad) {
			t.Errorf("unexpected edge app/src/main.cpp -> %s", bad)
		}
	}
	// #include_next and <...> do not short-circuit to path.Dir(f) alone.
	for _, want := range []string{"app/shared/types.h", "other/shared/types.h"} {
		if !hasEdge(a, "app/src/next.cpp", want) {
			t.Errorf("expected suffix edge app/src/next.cpp -> %s", want)
		}
	}
	if hasEdge(a, "app/src/next.cpp", "other/types.h") {
		t.Errorf("unexpected basename-only edge app/src/next.cpp -> other/types.h")
	}
}

func TestScopedUnresolvedTriggersAndPolyglotIsolation(t *testing.T) {
	baseFiles := map[string]string{
		// Contained CMake project with assembly source + nonstandard include.
		"native/CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(native LANGUAGES C)
enable_testing()
add_library(asm STATIC fast.s)
add_executable(asm_test asm_test.c)
target_link_libraries(asm_test asm)
add_executable(def_test def_test.c)
add_test(NAME asm COMMAND asm_test)
add_test(NAME def COMMAND def_test)
`,
		"native/fast.s":     ".globl fast\nfast:\n ret\n",
		"native/asm_test.c": "int main(void) { return 0; }\n",
		"native/def_test.c": "#include \"table.def\"\nint main(void) { return 0; }\n",
		"native/table.def":  "X(1)\n",
		"native/defs.inc":   "/* native helper */\n",
		// Contained Meson project with assembly source.
		"mlib/meson.build": "project('mlib', 'c')\nt = executable('mtest', 'fast.s', 'main.c')\ntest('mtest', t)\n",
		"mlib/fast.s":      ".globl mfast\nmfast:\n ret\n",
		"mlib/main.c":      "int main(void) { return 0; }\n",
		// Unrelated Go and Python projects in the same polyglot repo.
		"goapp/go.mod":         "module example.com/goapp\n\ngo 1.22\n",
		"goapp/app.go":         "package goapp\nfunc Value() int { return 1 }\n",
		"goapp/app_test.go":    "package goapp\nimport \"testing\"\nfunc TestValue(t *testing.T) { _ = Value() }\n",
		"pyapp/pyproject.toml": "[project]\nname = \"pyapp\"\nversion = \"0.1.0\"\n",
		"pyapp/app.py":         "def val():\n    return 1\n",
		"pyapp/test_app.py":    "from app import val\ndef test_val():\n    assert val() == 1\n",
	}

	a := analyze(t, baseFiles)
	for _, tc := range []struct{ file, wantScope string }{
		{"native/fast.s", "native"},
		{"native/table.def", "native"},
		{"mlib/fast.s", "mlib"},
	} {
		us := unresolvedOn(a, tc.file)
		if len(us) != 1 || us[0].ScopeDir != tc.wantScope {
			t.Fatalf("unresolved on %s = %+v, want 1 entry with ScopeDir=%q", tc.file, us, tc.wantScope)
		}
	}

	runSelect := func(t *testing.T, changedPath, newContent string) []string {
		t.Helper()
		headFiles := make(map[string]string, len(baseFiles))
		for k, v := range baseFiles {
			headFiles[k] = v
		}
		headFiles[changedPath] = newContent
		res := selector.Run(context.Background(), selector.Input{
			BaseTree: tree.NewMapTree(baseFiles),
			HeadTree: tree.NewMapTree(headFiles),
			Changed:  []selector.Changed{{Path: changedPath, Status: 'M'}},
			Ecos:     []eco.Ecosystem{New(), golang.New(nil), python.New(nil)},
			Scanner:  scancache.New(),
		})
		if res.Selection.Scope == model.TierFull {
			t.Fatalf("edit to %s unexpectedly widened to full: %+v", changedPath, res.Selection.Widening)
		}
		var ids []string
		for _, u := range res.Selection.Tests {
			ids = append(ids, u.Unit)
		}
		slices.Sort(ids)
		return ids
	}

	// Editing Go or Python outside native/ and mlib/ must NOT trigger C/C++ tests.
	if got := runSelect(t, "goapp/app.go", "package goapp\nfunc Value() int { return 2 }\n"); !slices.Equal(got, []string{"go:goapp"}) {
		t.Fatalf("Go edit selected %v, want [go:goapp]", got)
	}
	if got := runSelect(t, "pyapp/app.py", "def val():\n    return 2\n"); !slices.Equal(got, []string{"pyapp/test_app.py"}) {
		t.Fatalf("Python edit selected %v, want [pyapp/test_app.py]", got)
	}
	// Editing a file inside native/ MUST still trigger native's assembly and nonstandard-include tests, not mlib.
	gotNative := runSelect(t, "native/defs.inc", "/* updated */\n")
	for _, want := range []string{"cpp:cmake:native::test:asm", "cpp:cmake:native::test:def"} {
		if !slices.Contains(gotNative, want) {
			t.Errorf("native edit missed %s: got %v", want, gotNative)
		}
	}
	if slices.Contains(gotNative, "cpp:meson:mlib::test:mtest") {
		t.Errorf("native edit spuriously selected unrelated meson project: %v", gotNative)
	}

	// Non-contained CMake project (external target_include_directories) must fail closed to ScopeDir=".".
	nonContained := analyze(t, map[string]string{
		"native/CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(native LANGUAGES C)
enable_testing()
add_library(asm STATIC fast.s)
target_include_directories(asm PRIVATE ../shared)
add_executable(asm_test asm_test.c)
target_link_libraries(asm_test asm)
add_test(NAME asm COMMAND asm_test)
`,
		"native/fast.s":     ".globl fast\n",
		"native/asm_test.c": "int main(void) { return 0; }\n",
		"shared/defs.inc":   "/* shared */\n",
	})
	if us := unresolvedOn(nonContained, "native/fast.s"); len(us) != 1 || us[0].ScopeDir != "." {
		t.Fatalf("non-contained project fast.s unresolved = %+v, want ScopeDir=\".\"", us)
	}

	// Cross-root nonstandard include scopes to the common ancestor directory of includer and target.
	crossRoot := analyze(t, map[string]string{
		"outer/CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(outer LANGUAGES C)
enable_testing()
add_executable(outer_t outer.c)
add_subdirectory(child)
add_test(NAME outer COMMAND outer_t)
`,
		"outer/outer.c": `#include "child/table.def"
int main(void) { return 0; }
`,
		"outer/child/CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(child LANGUAGES C)
enable_testing()
add_executable(inner_t inner.c)
add_test(NAME inner COMMAND inner_t)
`,
		"outer/child/inner.c":   "int main(void) { return 0; }\n",
		"outer/child/table.def": "X(1)\n",
	})
	if us := unresolvedOn(crossRoot, "outer/child/table.def"); len(us) != 1 || us[0].ScopeDir != "outer" {
		t.Fatalf("cross-root nonstandard include unresolved = %+v, want ScopeDir=\"outer\"", us)
	}

	// Unresolved include with no literal tail: relative-inside scopes to project, "../" fails closed to ".".
	noTail := analyze(t, map[string]string{
		"native/CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(native LANGUAGES C)\nenable_testing()\nadd_executable(a a.c)\nadd_executable(b b.c)\nadd_test(NAME a COMMAND a)\nadd_test(NAME b COMMAND b)\n",
		"native/a.c":            "#include \"sub/\"\nint main(void) { return 0; }\n",
		"native/b.c":            "#include \"../\"\nint main(void) { return 0; }\n",
	})
	if us := unresolvedOn(noTail, "native/a.c"); len(us) != 1 || us[0].ScopeDir != "native" {
		t.Fatalf("no-tail inside project unresolved = %+v, want ScopeDir=\"native\"", us)
	}
	if us := unresolvedOn(noTail, "native/b.c"); len(us) != 1 || us[0].ScopeDir != "." {
		t.Fatalf("no-tail escaping project unresolved = %+v, want ScopeDir=\".\"", us)
	}
}

func TestSymlinkAliasIncludesAndScopedUnresolved(t *testing.T) {
	// Directory symlink pkg/v1 -> ../real/deep/inc where api.h has #include "../detail.h"
	// and pkg/detail.h also exists: POSIX resolves pkg/v1 -> real/deep/inc before "..",
	// so pkg/v1/api.h must still link real/deep/detail.h (no fail-open short-circuit).
	baseFiles := map[string]string{
		"pkg/CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(pkg LANGUAGES C)\nenable_testing()\nadd_executable(t main.c)\nadd_test(NAME t COMMAND t)\n",
		"pkg/main.c":         "#include \"v1/api.h\"\n#include \"link.h\"\nint main(void) { return VALUE + SIB; }\n",
		"pkg/detail.h":       "#define VALUE 99\n",
		"pkg/sibling.h":      "#define SIB 99\n",
		"real/deep/detail.h": "#define VALUE 1\n",
		"real/deep/inc/api.h": `#include "../detail.h"
#include "./sibling.h"
`,
		"real/deep/inc/sibling.h": "#define SIB 1\n",
	}
	baseLinks := map[string]string{
		"pkg/v1":     "../real/deep/inc",
		"pkg/link.h": "../real/deep/inc/api.h",
	}
	trBase := tree.NewMapTreeLinks(baseFiles, baseLinks)
	a, err := (&Eco{}).Analyze(context.Background(), trBase, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasEdge(a, "pkg/main.c", "pkg/v1/api.h") {
		t.Fatalf("missing edge pkg/main.c -> pkg/v1/api.h")
	}
	if !hasEdge(a, "pkg/v1/api.h", "real/deep/detail.h") {
		t.Fatalf("symlink alias failed open: missing edge pkg/v1/api.h -> real/deep/detail.h; edges=%+v", a.Edges)
	}
	if !hasEdge(a, "pkg/link.h", "real/deep/inc/sibling.h") {
		t.Fatalf("file symlink alias failed open: missing edge pkg/link.h -> real/deep/inc/sibling.h; edges=%+v", a.Edges)
	}

	// End-to-end selector check: editing real/deep/detail.h selects cpp:cmake:pkg::test:t.
	headFiles := make(map[string]string, len(baseFiles))
	for k, v := range baseFiles {
		headFiles[k] = v
	}
	headFiles["real/deep/detail.h"] = "#define VALUE 2\n"
	res := selector.Run(context.Background(), selector.Input{
		BaseTree: trBase,
		HeadTree: tree.NewMapTreeLinks(headFiles, baseLinks),
		Changed:  []selector.Changed{{Path: "real/deep/detail.h", Status: 'M'}},
		Ecos:     []eco.Ecosystem{New()},
		Scanner:  scancache.New(),
	})
	var got []string
	for _, u := range res.Selection.Tests {
		got = append(got, u.Unit)
	}
	if !slices.Contains(got, "cpp:cmake:pkg::test:t") {
		t.Fatalf("editing real/deep/detail.h missed cpp:cmake:pkg::test:t; selected=%v", got)
	}

	// Symlinked .s inside a contained project pointing outside p.dir must fail closed to ScopeDir=".".
	escTree := tree.NewMapTreeLinks(map[string]string{
		"native/CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(native LANGUAGES C)\nenable_testing()\nadd_executable(t main.c fast.s)\nadd_test(NAME t COMMAND t)\n",
		"native/main.c":         "int main(void) { return 0; }\n",
		"shared/fast.s":         ".globl fast\n",
	}, map[string]string{
		"native/fast.s": "../shared/fast.s",
	})
	aEsc, err := (&Eco{}).Analyze(context.Background(), escTree, nil)
	if err != nil {
		t.Fatal(err)
	}
	if us := unresolvedOn(aEsc, "native/fast.s"); len(us) != 1 || us[0].ScopeDir != "." {
		t.Fatalf("escaping symlink native/fast.s unresolved = %+v, want ScopeDir=\".\"", us)
	}

	// Symlinked .s staying inside p.dir remains scoped to p.dir.
	inTree := tree.NewMapTreeLinks(map[string]string{
		"native/CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(native LANGUAGES C)\nenable_testing()\nadd_executable(t main.c alias.s)\nadd_test(NAME t COMMAND t)\n",
		"native/main.c":         "int main(void) { return 0; }\n",
		"native/sub/fast.s":     ".globl fast\n",
	}, map[string]string{
		"native/alias.s": "sub/fast.s",
	})
	aIn, err := (&Eco{}).Analyze(context.Background(), inTree, nil)
	if err != nil {
		t.Fatal(err)
	}
	if us := unresolvedOn(aIn, "native/alias.s"); len(us) != 1 || us[0].ScopeDir != "native" {
		t.Fatalf("in-project symlink native/alias.s unresolved = %+v, want ScopeDir=\"native\"", us)
	}
}
