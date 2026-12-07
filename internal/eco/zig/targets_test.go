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

func lexExpr(t *testing.T, s string) []zigscan.Token {
	t.Helper()
	lx := zigscan.Lex([]byte(s))
	if lx.Uncertain {
		t.Fatalf("lex %q: %s", s, lx.UncertainReason)
	}
	return lx.Tokens
}
