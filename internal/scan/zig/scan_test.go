package zig

import (
	"reflect"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func TestScanImportsEmbedsCImportAndTests(t *testing.T) {
	src := `//! Container doc comment: @import("ignored.zig")
const std = @import("std");
const builtin = @import("builtin");
const math = @import("./math.zig");
const util = @import("../shared/util.zig");
const core = @import("core_mod");
const dyn = @import(mod_name);
const data = @embedFile("fixtures/data.json");
const dyn_data = @embedFile(getPath());
const c = @cImport({
    @cDefine("_GNU_SOURCE", "1");
    @cInclude("foo/bar.h");
    @cInclude(hdr_name);
});
const c_dyn = @cImport(expr);

// Line comment with @import("commented.zig") and test "fake" {}
const ml =
    \\@import("multiline.zig")
    \\test "not a test" {}
;
const cstr = c"hello \"@import(\\\"cstr.zig\\\")\"";
const ch = '"';
const escaped_ident = @"import";
const quoted_test = @"test";

pub fn helper() void {
    const test_var = 1;
    _ = test_var;
}

test "adds numbers" {
    _ = math;
}

test {
    _ = util;
}

test Foo {
    _ = core;
}
`
	got := Scan([]byte(src))
	if got.Uncertain {
		t.Fatalf("unexpected uncertain: %s", got.UncertainReason)
	}
	wantImports := []model.ImportRef{
		{Kind: model.ImportZigImport, Spec: "std", Suffix: ImportStd, Line: 2},
		{Kind: model.ImportZigImport, Spec: "builtin", Suffix: ImportStd, Line: 3},
		{Kind: model.ImportZigImport, Spec: "./math.zig", Suffix: ImportFile, Line: 4},
		{Kind: model.ImportZigImport, Spec: "../shared/util.zig", Suffix: ImportFile, Line: 5},
		{Kind: model.ImportZigImport, Spec: "core_mod", Suffix: ImportModule, Line: 6},
		{Kind: model.ImportZigImport, Dynamic: true, Line: 7},
		{Kind: model.ImportZigEmbed, Spec: "fixtures/data.json", Line: 8},
		{Kind: model.ImportZigEmbed, Dynamic: true, Line: 9},
		{Kind: model.ImportZigCInclude, Spec: "foo/bar.h", Line: 12},
		{Kind: model.ImportZigCInclude, Dynamic: true, Line: 13},
		{Kind: model.ImportZigCInclude, Dynamic: true, Line: 15},
	}
	if !reflect.DeepEqual(got.Imports, wantImports) {
		t.Fatalf("imports mismatch:\n got: %+v\nwant: %+v", got.Imports, wantImports)
	}
	if got.Zig == nil || !got.Zig.HasTests || !got.Zig.HasCImport {
		t.Fatalf("Zig metadata mismatch: %+v", got.Zig)
	}
	wantNames := []string{"adds numbers", "Foo"}
	if !reflect.DeepEqual(got.Zig.TestNames, wantNames) {
		t.Fatalf("TestNames = %v, want %v", got.Zig.TestNames, wantNames)
	}
}

func TestScanTrailingCommasAndEscapes(t *testing.T) {
	src := "\xef\xbb\xbfconst a = @import(\n  \"./a\\x2eb.zig\",\n);\nconst b = @embedFile(\n  \"data/\\u{61}.txt\",\n);\n"
	got := Scan([]byte(src))
	if got.Uncertain {
		t.Fatalf("unexpected uncertain: %s", got.UncertainReason)
	}
	want := []model.ImportRef{
		{Kind: model.ImportZigImport, Spec: "./a.b.zig", Suffix: ImportFile, Line: 1},
		{Kind: model.ImportZigEmbed, Spec: "data/a.txt", Line: 4},
	}
	if !reflect.DeepEqual(got.Imports, want) {
		t.Fatalf("got %+v, want %+v", got.Imports, want)
	}
}

func TestScanNonTestUsesOfTestWord(t *testing.T) {
	src := `const S = struct {
    test_field: i32,
    pub fn run(s: anytype) void {
        _ = s.test;
    }
};
`
	got := Scan([]byte(src))
	if got.Uncertain || got.Zig == nil || got.Zig.HasTests {
		t.Fatalf("false positive test detection: %+v", got)
	}
}

func TestScanUncertain(t *testing.T) {
	cases := []struct {
		name string
		src  []byte
		want string
	}{
		{"unterminated string", []byte(`const a = "abc` + "\n" + `const b = @import("x.zig");`), "unterminated_string"},
		{"unterminated cstring", []byte(`const a = c"abc`), "unterminated_string"},
		{"unterminated char", []byte(`const a = 'a`), "unterminated_char"},
		{"empty char", []byte(`const a = '';`), "unterminated_char"},
		{"unbalanced open", []byte(`const a = @import("a.zig"); fn f() {`), "unbalanced_brackets"},
		{"unbalanced close", []byte(`const a = @import("a.zig"); )`), "unbalanced_brackets"},
		{"mismatched brackets", []byte(`const a = f(];`), "unbalanced_brackets"},
		{"binary nul", []byte("const a = 1;\x00"), "binary_content"},
		{"invalid utf8", []byte("const a = 1; // \xff\xfe"), "invalid_utf8"},
		{"deep nesting", []byte(strings.Repeat("(", 600)), "deep_nesting"},
		{"too large", make([]byte, MaxFileSize+1), "file_too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Scan(tc.src)
			if !got.Uncertain || got.UncertainReason != tc.want {
				t.Fatalf("got uncertain=%v reason=%q, want %q", got.Uncertain, got.UncertainReason, tc.want)
			}
		})
	}
}

// A test block that follows a container field (a file used as a struct) is still a test declaration.
func TestScanTestAfterContainerField(t *testing.T) {
	src := "const Self = @This();\ncount: u32,\n\ntest \"inc\" {\n    var s: Self = .{ .count = 0 };\n    s.count += 1;\n}\n"
	got := Scan([]byte(src))
	if got.Uncertain || got.Zig == nil || !got.Zig.HasTests || !reflect.DeepEqual(got.Zig.TestNames, []string{"inc"}) {
		t.Fatalf("test after a container field not detected: %+v", got.Zig)
	}
}

// @import of a .zon file is a file import, not a named module.
func TestClassifyImportSpecZon(t *testing.T) {
	for spec, want := range map[string]string{
		"build.zig.zon": ImportFile,
		"config.zon":    ImportFile,
		"data/x.zon":    ImportFile,
		"util.zig":      ImportFile,
		"util":          ImportModule,
		"std":           ImportStd,
	} {
		if got := ClassifyImportSpec(spec); got != want {
			t.Errorf("ClassifyImportSpec(%q) = %q, want %q", spec, got, want)
		}
	}
}
