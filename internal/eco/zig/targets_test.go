package zig

import (
	"context"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/model"
	zigscan "github.com/qxbao/bgraph/internal/scan/zig"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/tree"
)

func analyzeMap(t *testing.T, files map[string]string) (*Eco, tree.Tree, *eco.Analysis) {
	t.Helper()
	tr := tree.NewMapTree(files)
	e := New()
	a, err := e.Analyze(context.Background(), tr, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	return e, tr, a
}

func unitByID(a *eco.Analysis, id string) *model.TestUnit {
	for i := range a.Tests {
		if a.Tests[i].ID == id {
			return &a.Tests[i]
		}
	}
	return nil
}

func hasEdge(a *eco.Analysis, from, to string) bool {
	for _, e := range a.Edges {
		if e.From == from && e.To == to {
			return true
		}
	}
	return false
}

// The `zig init` template tests the executable's root module: `addTest(.{ .root_module = exe.root_module })`.
func TestAddTestOfArtifactRootModule(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const mod = b.addModule("demo", .{ .root_source_file = b.path("src/root.zig") });
    const exe = b.addExecutable(.{
        .name = "demo",
        .root_module = b.createModule(.{
            .root_source_file = b.path("src/main.zig"),
            .imports = &.{ .{ .name = "demo", .module = mod } },
        }),
    });
    const mod_tests = b.addTest(.{ .root_module = mod });
    const exe_tests = b.addTest(.{ .root_module = exe.root_module });
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(mod_tests).step);
    test_step.dependOn(&b.addRunArtifact(exe_tests).step);
    b.installArtifact(exe);
}
`,
		"src/root.zig": "pub fn add(a: i32, b: i32) i32 { return a + b; }\ntest \"add\" {}\n",
		"src/main.zig": "const demo = @import(\"demo\");\npub fn main() void { _ = demo.add(1, 2); }\ntest \"main\" {}\n",
	})
	u := unitByID(a, "zig:.::test:src/main.zig")
	if u == nil || u.Runner != RunnerZigBuild || u.Package != "test" {
		t.Fatalf("exe root module test unit: %+v (tests %+v)", u, a.Tests)
	}
	if unitByID(a, UnitID(".", "")) != nil {
		t.Fatalf("project must not be opaque: %+v", a.Tests)
	}
	if !hasEdge(a, "src/main.zig", "src/root.zig") {
		t.Fatalf("missing module edge main.zig → root.zig: %+v", a.Edges)
	}
	for _, u := range a.Unresolved {
		if u.Spec == "demo" {
			t.Fatalf("binding of exe.root_module not applied: %+v", u)
		}
	}
}

// A root_module of an unknown artifact fails closed.
func TestAddTestOfUnknownArtifactIsOpaque(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const exe = makeExe(b);
    const tests = b.addTest(.{ .root_module = exe.root_module });
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
`,
		"src/main.zig": "test \"x\" {}\n",
	})
	if unitByID(a, UnitID(".", "")) == nil {
		t.Fatalf("unknown artifact root module must make the project opaque: %+v", a.Tests)
	}
}

// Only the exact LazyPath forms are read: anything else fails closed.
func TestExtractPathExprExactForms(t *testing.T) {
	src := `const std = @import("std");
pub fn build(bld: *std.Build) void {
    const t1 = bld.addTest(.{ .root_source_file = bld.path("src/a.zig") });
    const t2 = bld.addTest(.{ .root_source_file = if (x) bld.path("src/b.zig") else bld.path("src/c.zig") });
    _ = t1; _ = t2;
}
`
	m := parseBuildZig([]byte(src))
	if m.opaque == "" || !strings.Contains(m.opaque, "computed addTest target") {
		t.Fatalf("conditional root_source_file must fail closed: opaque=%q tests=%+v", m.opaque, m.tests)
	}
	for _, tc := range []struct{ expr, want string }{
		{`b.path("src/a.zig")`, "src/a.zig"},
		{`"src/a.zig"`, "src/a.zig"},
		{`.{ .path = "src/a.zig" }`, "src/a.zig"},
		{`.{ .cwd_relative = "src/a.zig" }`, "src/a.zig"},
		{`dep.path("src/a.zig")`, ""},
		{`b.path("src/a.zig").dirname()`, ""},
		{`b.pathJoin(&.{ "src", "a.zig" })`, ""},
		{`.{ .path = "src/a.zig", .extra = 1 }`, ""},
		{`foo(b.path("src/a.zig"))`, ""},
		{`.{ .src_path = .{ .owner = b, .sub_path = "x" } }`, ""},
	} {
		toks := lexExpr(t, tc.expr)
		if got := extractPathExpr(toks, "b"); got != tc.want {
			t.Errorf("extractPathExpr(%s) = %q, want %q", tc.expr, got, tc.want)
		}
	}
}

// A test step that runs something besides addTest targets (an executable, a system command) makes the project opaque.
func TestTestStepWithNonTestDependencyIsOpaque(t *testing.T) {
	for name, dep := range map[string]string{
		"run exe":        "const run_exe = b.addRunArtifact(exe);\n    test_step.dependOn(&run_exe.step);",
		"system command": "const cmd = b.addSystemCommand(&.{ \"sh\", \"check.sh\" });\n    test_step.dependOn(&cmd.step);",
	} {
		src := `const std = @import("std");
pub fn build(b: *std.Build) void {
    const exe = b.addExecutable(.{ .name = "x", .root_source_file = b.path("src/main.zig") });
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
    ` + dep + `
}
`
		if m := parseBuildZig([]byte(src)); m.opaque == "" {
			t.Errorf("%s: test step with a non-test dependency must be opaque", name)
		}
	}
	// Steps depending on steps and on the install step stay precise.
	src := `const std = @import("std");
pub fn build(b: *std.Build) void {
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    const unit = b.step("test-unit", "Unit tests");
    unit.dependOn(&b.addRunArtifact(tests).step);
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(unit);
    test_step.dependOn(b.getInstallStep());
}
`
	if m := parseBuildZig([]byte(src)); m.opaque != "" {
		t.Fatalf("step → step and install dependencies must stay precise: %q", m.opaque)
	}
}

// Two addTest declarations with the same root are one unit that runs both steps and needs zig build if either does
// (the first one alone would run with `zig test`, without libc).
func TestDuplicateAddTestRootsMerged(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const plain = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    const wired = b.addTest(.{ .root_source_file = b.path("src/t.zig"), .link_libc = true });
    const s1 = b.step("test", "plain");
    s1.dependOn(&b.addRunArtifact(plain).step);
    const s2 = b.step("test-libc", "libc");
    s2.dependOn(&b.addRunArtifact(wired).step);
}
`,
		"src/t.zig": "test \"t\" {}\n",
	})
	if len(a.Tests) != 1 {
		t.Fatalf("want one merged unit, got %+v", a.Tests)
	}
	u := a.Tests[0]
	if u.Runner != RunnerZigBuild || u.Package != "test test-libc" {
		t.Fatalf("merged unit must run both steps: %+v", u)
	}
}

// A declared test root outside the project directory gets a path relative to the project.
func TestTestRootOutsideProject(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"pkg/build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const tests = b.addTest(.{ .root_source_file = b.path("../shared/t.zig") });
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&tests.step);
}
`,
		"shared/t.zig": "test \"t\" {}\n",
	})
	u := unitByID(a, "zig:pkg::test:../shared/t.zig")
	if u == nil || u.Runner != RunnerZigTest || u.Package != "../shared/t.zig" {
		t.Fatalf("root outside project: %+v", a.Tests)
	}
}

// A standalone test that needs named modules, in a project whose build.zig has no test step, makes the project opaque.
func TestStandaloneTestNeedingBuildIsOpaque(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    _ = b.addModule("util", .{ .root_source_file = b.path("src/util.zig") });
}
`,
		"src/util.zig":   "pub const x = 1;\n",
		"src/a_test.zig": "const util = @import(\"util\");\ntest \"a\" { _ = util.x; }\n",
		"src/b_test.zig": "const root = @import(\"root\");\ntest \"b\" {}\n",
	})
	if unitByID(a, UnitID(".", "")) == nil || len(a.Tests) != 1 {
		t.Fatalf("want the opaque project unit only, got %+v", a.Tests)
	}
	// Without such a test the standalone files stay precise `zig test` units (@import("root") is the file itself).
	_, _, a = analyzeMap(t, map[string]string{
		"build.zig":      "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
		"src/b_test.zig": "const root = @import(\"root\");\ntest \"b\" {}\n",
	})
	if u := unitByID(a, "zig:.::test:src/b_test.zig"); u == nil || u.Runner != RunnerZigTest {
		t.Fatalf("standalone test: %+v", a.Tests)
	}
}

// Normal projects reach their local path dependencies' package inputs (e.g. C sources compiled by their build.zig).
func TestLocalDependencyInputsReachConsumer(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig.zon": ".{ .name = .app, .version = \"0.1.0\", .dependencies = .{ .clib = .{ .path = \"libs/clib\" } } }\n",
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
`,
		"src/t.zig":               "test \"t\" {}\n",
		"libs/clib/build.zig.zon": ".{ .name = .clib, .version = \"0.1.0\" }\n",
		"libs/clib/build.zig":     "const std = @import(\"std\");\npub fn build(b: *std.Build) void {\n    const lib = b.addLibrary(.{ .name = \"c\", .root_source_file = b.path(\"src/c.zig\") });\n    lib.addCSourceFiles(.{ .files = &.{\"src/impl.c\"} });\n}\n",
		"libs/clib/src/c.zig":     "pub const y = 1;\n",
		"libs/clib/src/impl.c":    "int f(void) { return 1; }\n",
	})
	if !hasEdge(a, sharedNode("."), sharedNode("libs/clib")) {
		t.Fatalf("consumer must reach the dependency's package inputs: %+v", a.Edges)
	}
	if !hasEdge(a, sharedNode("libs/clib"), "libs/clib/src/impl.c") {
		t.Fatalf("dependency C source not wired: %+v", a.Edges)
	}
}

// A .path dependency outside the repository is not a repository-wide unresolved import.
func TestOutOfTreePathDependency(t *testing.T) {
	e, tr, a := analyzeMap(t, map[string]string{
		"build.zig.zon": ".{ .name = .app, .version = \"0.1.0\", .dependencies = .{ .ext = .{ .path = \"../../vendor/ext\" } } }\n",
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const ext = b.dependency("ext", .{});
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    tests.root_module.addImport("ext", ext.module("ext"));
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
`,
		"src/t.zig":       "const ext = @import(\"ext\");\ntest \"t\" {}\n",
		"other/build.zig": "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
	})
	for _, u := range a.Unresolved {
		t.Errorf("unexpected unresolved: %+v", u)
	}
	if !hasEdge(a, "src/t.zig", sharedNode(".")) {
		t.Fatalf("import of an out-of-tree dependency must depend on the project manifest: %+v", a.Edges)
	}
	// A manifest change in another project does not reach this one.
	ws, ok := e.ClassifyChange("other/build.zig", tr, tree.NewMapTree(map[string]string{
		"other/build.zig": "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b.step(\"x\", \"\"); }\n",
	}), a)
	if !ok || len(ws) != 1 || ws[0].Scope != "other" {
		t.Fatalf("widening of other/build.zig: %+v", ws)
	}
}

// An opaque project is not widened by a manifest change in an unrelated project.
func TestOpaqueProjectNotWidenedByUnrelatedManifest(t *testing.T) {
	files := map[string]string{
		"a/build.zig":  "const std = @import(\"std\");\nconst helper = @import(\"helper.zig\");\npub fn build(b: *std.Build) void { helper.add(b); }\n",
		"a/helper.zig": "pub fn add(b: anytype) void { _ = b; }\n",
		"b/build.zig":  "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
	}
	e, tr, a := analyzeMap(t, files)
	head := map[string]string{}
	for k, v := range files {
		head[k] = v
	}
	head["b/build.zig"] = "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b.step(\"x\", \"\"); }\n"
	ws, ok := e.ClassifyChange("b/build.zig", tr, tree.NewMapTree(head), a)
	if !ok {
		t.Fatal("manifest not claimed")
	}
	for _, w := range ws {
		if w.Scope == "a" {
			t.Fatalf("opaque project a widened by b/build.zig: %+v", ws)
		}
	}
}

// Files a declared test reaches are not rescanned without the test's bindings, and files no test reaches report no unknown
// named modules.
func TestSecondPassKeepsTargetBindings(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const helper = b.createModule(.{ .root_source_file = b.path("src/helper.zig") });
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    tests.root_module.addImport("helper", helper);
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
`,
		"src/t.zig":      "const lib = @import(\"lib.zig\");\ntest \"t\" { _ = lib; }\n",
		"src/lib.zig":    "const helper = @import(\"helper\");\nconst root = @import(\"root\");\npub const x = 1;\n",
		"src/helper.zig": "pub const y = 2;\n",
		"src/main.zig":   "const cfg = @import(\"config\");\nconst root = @import(\"root\");\npub fn main() void {}\n",
		"src/root.zig":   "pub const z = 3;\n",
	})
	for _, u := range a.Unresolved {
		t.Errorf("unexpected unresolved: %+v", u)
	}
	if !hasEdge(a, "src/lib.zig", "src/t.zig") {
		t.Fatalf("@import(\"root\") in the test closure must link to the test root: %+v", a.Edges)
	}
	if hasEdge(a, "src/lib.zig", "src/root.zig") || hasEdge(a, "src/main.zig", "src/root.zig") {
		t.Fatalf("@import(\"root\") must not be guessed as src/root.zig: %+v", a.Edges)
	}
}

// A target binding resolves against the test's project, even from a file of another project in the closure.
func TestTargetBindingResolvedAgainstTestProject(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"app/build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const helper = b.createModule(.{ .root_source_file = b.path("src/helper.zig") });
    const tests = b.addTest(.{ .root_source_file = b.path("src/t.zig") });
    tests.root_module.addImport("helper", helper);
    const test_step = b.step("test", "Run tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
`,
		"app/src/t.zig":      "const shared = @import(\"../../lib/src/shared.zig\");\ntest \"t\" { _ = shared; }\n",
		"app/src/helper.zig": "pub const y = 2;\n",
		"lib/build.zig":      "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
		"lib/src/shared.zig": "const helper = @import(\"helper\");\npub const x = 1;\n",
	})
	if !hasEdge(a, "lib/src/shared.zig", "app/src/helper.zig") {
		t.Fatalf("binding must resolve in the test's project: %+v", a.Edges)
	}
}

// ClassifyChange parses each tree's manifests once.
func TestClassifyChangeMemoizesProjects(t *testing.T) {
	e, tr, a := analyzeMap(t, map[string]string{
		"build.zig": "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
	})
	first := e.projectsOf(tr)
	e.ClassifyChange("build.zig", tr, tr, a)
	if second := e.projectsOf(tr); len(first) == 0 || second["."] != first["."] {
		t.Fatal("projects of a tree are not memoized")
	}
}

func lexExpr(t *testing.T, s string) []zigscan.Token {
	t.Helper()
	lx := zigscan.Lex([]byte(s))
	if lx.Uncertain {
		t.Fatalf("lex %q: %s", s, lx.UncertainReason)
	}
	return lx.Tokens
}

// @import of a .zon file is a file edge, not an unknown named module.
func TestZonImportIsFile(t *testing.T) {
	_, _, a := analyzeMap(t, map[string]string{
		"build.zig":      "const std = @import(\"std\");\npub fn build(b: *std.Build) void { _ = b; }\n",
		"src/t.zig":      "const cfg = @import(\"config.zon\");\ntest \"t\" { _ = cfg; }\n",
		"src/config.zon": ".{ .x = 1 }\n",
	})
	for _, u := range a.Unresolved {
		t.Errorf("unexpected unresolved: %+v", u)
	}
	if !hasEdge(a, "src/t.zig", "src/config.zon") {
		t.Fatalf("missing .zon edge: %+v", a.Edges)
	}
	if u := unitByID(a, "zig:.::test:src/t.zig"); u == nil || u.Runner != RunnerZigTest {
		t.Fatalf("a .zon import does not need zig build: %+v", a.Tests)
	}
}
