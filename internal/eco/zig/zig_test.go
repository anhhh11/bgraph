package zig

import (
	"context"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestUnitIDRoundTrip(t *testing.T) {
	cases := []struct {
		dir, target, want string
	}{
		{".", "src/math.zig", "zig:.::test:src/math.zig"},
		{"", "src/math.zig", "zig:.::test:src/math.zig"},
		{"packages/core", "src/a.zig", "zig:packages/core::test:src/a.zig"},
		{"packages/core", "", "zig:packages/core::all"},
		{"a:b%c", "x:y%z.zig", "zig:a%3Ab%25c::test:x%3Ay%25z.zig"},
	}
	for _, tc := range cases {
		id := UnitID(tc.dir, tc.target)
		if id != tc.want {
			t.Errorf("UnitID(%q, %q) = %q, want %q", tc.dir, tc.target, id, tc.want)
		}
		gotDir, gotTarget, ok := ParseUnitID(id)
		wantDir := tc.dir
		if wantDir == "" {
			wantDir = "."
		}
		if !ok || gotDir != wantDir || gotTarget != tc.target {
			t.Errorf("ParseUnitID(%q) = (%q, %q, %v), want (%q, %q, true)", id, gotDir, gotTarget, ok, wantDir, tc.target)
		}
	}
	for _, bad := range []string{"", "go:a", "zig:", "zig:::all", "zig:.::test:", "zig:::test:a"} {
		if _, _, ok := ParseUnitID(bad); ok {
			t.Errorf("ParseUnitID(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestFastExitNoZigProjects(t *testing.T) {
	tr := tree.NewMapTree(map[string]string{
		"package.json":  `{"name":"web"}`,
		"src/index.ts":  "export const x = 1\n",
		"scripts/x.zig": "const std = @import(\"std\");\n",
	})
	e := New()
	a, err := e.Analyze(context.Background(), tr, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Projects) != 0 || len(a.Tests) != 0 || len(a.Roles) != 0 {
		t.Fatalf("expected empty analysis for non-Zig repo, got %+v", a)
	}
	if ws, ok := e.ClassifyChange("scripts/x.zig", tr, tr, a); ok || len(ws) != 0 {
		t.Fatalf("stray .zig in non-Zig repo must not be claimed: ws=%+v ok=%v", ws, ok)
	}
}

func TestAnalyzeBuildZigModulesTestsAndEmbed(t *testing.T) {
	tr := tree.NewMapTree(map[string]string{
		"build.zig.zon": `.{
    .name = .demo,
    .version = "0.1.0",
    .dependencies = .{
        .util = .{ .path = "packages/util" },
        .ext = .{ .url = "https://example.com/ext.tar.gz", .hash = "1220deadbeef" },
    },
}`,
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const core = b.addModule("core", .{ .root_source_file = b.path("src/core.zig") });
    const util_dep = b.dependency("util", .{});
    const t1 = b.addTest(.{ .root_source_file = b.path("src/math_test.zig") });
    const t2 = b.addTest(.{ .root_source_file = b.path("src/core_test.zig") });
    t2.root_module.addImport("core", core);
    t2.root_module.addImport("util", util_dep.module("util"));
    const step_core = b.step("test-core", "Run core tests");
    const run_t2 = b.addRunArtifact(t2);
    step_core.dependOn(&run_t2.step);
    const test_step = b.step("test", "Run unit tests");
    test_step.dependOn(&b.addRunArtifact(t1).step);
}
`,
		"src/math.zig":      `pub fn add(a: i32, b: i32) i32 { return a + b; }`,
		"src/math_test.zig": `const m = @import("./math.zig"); const d = @embedFile("data.txt"); test "add" { _ = m; _ = d; }`,
		"src/data.txt":      "hello\n",
		"src/core.zig":      `const ext = @import("ext"); pub fn v() i32 { _ = ext; return 1; }`,
		"src/core_test.zig": `const c = @import("core"); const u = @import("util"); test "core" { _ = c; _ = u; }`,
		"packages/util/build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    _ = b.addModule("util", .{ .root_source_file = b.path("src/lib.zig") });
}
`,
		"packages/util/src/lib.zig": `pub fn hi() i32 { return 7; }`,
	})
	a, err := New().Analyze(context.Background(), tr, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Projects) != 2 {
		t.Fatalf("projects = %+v, want 2", a.Projects)
	}
	byID := map[string]model.TestUnit{}
	for _, u := range a.Tests {
		byID[u.ID] = u
	}
	u1, ok1 := byID[UnitID(".", "src/math_test.zig")]
	u2, ok2 := byID[UnitID(".", "src/core_test.zig")]
	if !ok1 || !ok2 {
		t.Fatalf("units = %+v", a.Tests)
	}
	if u1.Runner != RunnerZigTest {
		t.Errorf("standalone math_test runner = %q, want %q", u1.Runner, RunnerZigTest)
	}
	if u2.Runner != RunnerZigBuild || u2.Package != "test-core" {
		t.Errorf("module core_test runner=%q package=%q, want %q / test-core", u2.Runner, u2.Package, RunnerZigBuild)
	}
	if len(a.Unresolved) != 0 {
		t.Errorf("unexpected unresolved: %+v", a.Unresolved)
	}
}

func TestClassifyChangeHarmlessCommentAndManifestWidening(t *testing.T) {
	base := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    _ = b.addTest(.{ .root_source_file = b.path("src/a.zig") });
}`,
		"src/a.zig": `test "a" {}`,
	})
	same := tree.NewMapTree(map[string]string{
		"build.zig": "// harmless comment\nconst std = @import(\"std\");\npub fn build(b: *std.Build) void {\n    _ = b.addTest(.{ .root_source_file = b.path(\"src/a.zig\") });\n}",
		"src/a.zig": `test "a" {}`,
	})
	changed := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    _ = b.addTest(.{ .root_source_file = b.path("src/b.zig") });
}`,
		"src/a.zig": `test "a" {}`,
		"src/b.zig": `test "b" {}`,
	})
	e := New()
	a, _ := e.Analyze(context.Background(), same, scancache.New())
	if ws, ok := e.ClassifyChange("build.zig", base, same, a); !ok || len(ws) != 0 {
		t.Fatalf("comment-only build.zig edit: ws=%+v ok=%v, want claimed with 0 widenings", ws, ok)
	}
	a2, _ := e.Analyze(context.Background(), changed, scancache.New())
	ws, ok := e.ClassifyChange("build.zig", base, changed, a2)
	if !ok || len(ws) != 1 || ws[0].Reason != model.ReasonManifestChanged || ws[0].Eco != Name || !ws[0].Exact {
		t.Fatalf("semantic build.zig edit: ws=%+v ok=%v", ws, ok)
	}
}

func TestOpaqueWholeHelperImportAndComputedCSources(t *testing.T) {
	// 1. Helper @import alongside a static addTest must still mark the project opaque with Whole: true.
	trHelper := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
const helpers = @import("./build_tests.zig");
pub fn build(b: *std.Build) void {
    _ = b.addTest(.{ .root_source_file = b.path("src/unit_test.zig") });
    helpers.addIntegrationTests(b);
}
`,
		"build_tests.zig":   `pub fn addIntegrationTests(_: anytype) void {}`,
		"src/unit_test.zig": `test "unit" {}`,
	})
	a, err := New().Analyze(context.Background(), trHelper, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Tests) != 1 || a.Tests[0].ID != UnitID(".", "") || !a.Tests[0].Whole {
		t.Fatalf("helper @import should yield opaque Whole unit, got %+v", a.Tests)
	}

	// 2. Non-literal addCSourceFiles must fail closed as opaque Whole unit.
	trDynC := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const t = b.addTest(.{ .root_source_file = b.path("src/a_test.zig") });
    t.addCSourceFiles(.{ .root = b.path("csrc"), .files = getFiles() });
}
`,
		"src/a_test.zig": `test "a" {}`,
		"csrc/foo.c":     `int foo(void) { return 1; }`,
	})
	a2, err := New().Analyze(context.Background(), trDynC, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(a2.Tests) != 1 || a2.Tests[0].ID != UnitID(".", "") || !a2.Tests[0].Whole {
		t.Fatalf("dynamic addCSourceFiles should yield opaque Whole unit, got %+v", a2.Tests)
	}
}

func TestPerTargetModuleUnresolvedNotSuppressed(t *testing.T) {
	// Target 1 binds "foo" cleanly (setting b.scanned[src/shared.zig]=true);
	// Target 2 shares src/shared.zig without binding "foo" → must still emit Unresolved for "foo".
	tr := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const foo = b.createModule(.{ .root_source_file = b.path("src/foo.zig") });
    const t1 = b.addTest(.{ .root_source_file = b.path("src/t1.zig") });
    t1.root_module.addImport("foo", foo);
    const t2 = b.addTest(.{ .root_source_file = b.path("src/t2.zig") });
    _ = t2;
}
`,
		"src/foo.zig":    `pub const x = 1;`,
		"src/shared.zig": `const foo = @import("foo"); pub const y = foo.x;`,
		"src/t1.zig":     `const s = @import("./shared.zig"); test "t1" { _ = s; }`,
		"src/t2.zig":     `const s = @import("./shared.zig"); test "t2" { _ = s; }`,
	})
	a, err := New().Analyze(context.Background(), tr, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range a.Unresolved {
		if u.File == "src/shared.zig" && u.Spec == "foo" && u.Class == model.UnresolvedUnknown {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected Unresolved for unbound module foo in Target 2, got %+v", a.Unresolved)
	}
}

func TestMultiTargetCustomStepAndLiteralAddCSourceFiles(t *testing.T) {
	tr := tree.NewMapTree(map[string]string{
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const t1 = b.addTest(.{ .root_source_file = b.path("src/int1_test.zig") });
    t1.addCSourceFiles(.{
        .root = b.path("csrc"),
        .files = &.{ "a.c", "sub/b.c" },
        .flags = &.{ "-Wall" },
    });
    const t2 = b.addTest(.{ .root_source_file = b.path("src/int2_test.zig") });
    const step_int = b.step("test-integration", "Run integration tests");
    step_int.dependOn(&b.addRunArtifact(t1).step);
    step_int.dependOn(&b.addRunArtifact(t2).step);
}
`,
		"src/int1_test.zig": `test "int1" {}`,
		"src/int2_test.zig": `test "int2" {}`,
		"csrc/a.c":          `int a(void) { return 1; }`,
		"csrc/sub/b.c":      `int b(void) { return 2; }`,
	})
	a, err := New().Analyze(context.Background(), tr, scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Tests) != 2 {
		t.Fatalf("tests = %+v, want 2", a.Tests)
	}
	for _, u := range a.Tests {
		if u.Runner != RunnerZigBuild || u.Package != "test-integration" {
			t.Errorf("unit %s: runner=%q package=%q, want %q / test-integration", u.ID, u.Runner, u.Package, RunnerZigBuild)
		}
	}
	hasEdge := func(to string) bool {
		for _, e := range a.Edges {
			if e.From == sharedNode(".") && e.To == to {
				return true
			}
		}
		return false
	}
	if !hasEdge("csrc/a.c") || !hasEdge("csrc/sub/b.c") {
		t.Errorf("expected sharedNode edges to csrc/a.c and csrc/sub/b.c, edges=%+v", a.Edges)
	}
}
