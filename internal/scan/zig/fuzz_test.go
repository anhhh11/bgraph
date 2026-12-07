package zig

import (
	"reflect"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

var fuzzSeeds = []string{
	`const std = @import("std"); const a = @import("./a.zig"); const m = @import("mod"); const d = @import(x);`,
	`const f = @embedFile("a.txt"); const g = @embedFile(p); const c = @cImport({ @cInclude("foo.h"); @cInclude(h); });`,
	`const ml = \\@import("no.zig")` + "\n" + `    \\test "no" {}` + "\n;",
	`const s = c"hello \"world\""; const ch = '\''; const id = @"import"; const q = @"test";`,
	`test "unit" { _ = @import("helper.zig"); } test { } test Decl { }`,
	"\xef\xbb\xbf// doc\n/// comment\n//! container\nconst a = @import(\"a.zig\");\n",
	`"unterminated`, `c"unterminated`, `'a`, `''`, `@"unterminated`, `(((`, `)))`, `{[(}])`,
	"1_000 0xFF 1.5e-3 0x1p+2",
	"\x00", "\xff\xfe",
}

func FuzzScan(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		a := Scan([]byte(src))
		b := Scan([]byte(src))
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("non-deterministic: %+v vs %+v", a, b)
		}
		if a.Uncertain != (a.UncertainReason != "") {
			t.Fatalf("inconsistent uncertain flag: %+v", a)
		}
		if a.Imports == nil {
			t.Fatal("nil Imports")
		}
		maxLine := strings.Count(src, "\n") + 1
		importRefs, embedRefs := 0, 0
		for _, r := range a.Imports {
			if r.Line < 1 || r.Line > maxLine {
				t.Fatalf("line %d out of range [1,%d]: %+v", r.Line, maxLine, r)
			}
			if r.Kind == "" {
				t.Fatalf("empty kind: %+v", r)
			}
			switch r.Kind {
			case model.ImportZigImport:
				importRefs++
				if !r.Dynamic && r.Spec == "" {
					t.Fatalf("static @import without spec: %+v", r)
				}
			case model.ImportZigEmbed:
				embedRefs++
				if !r.Dynamic && r.Spec == "" {
					t.Fatalf("static @embedFile without spec: %+v", r)
				}
			}
		}
		// Invariant: every @import and @embedFile builtin token yields a corresponding ImportRef.
		if a.UncertainReason != "file_too_large" && a.UncertainReason != "binary_content" && a.UncertainReason != "invalid_utf8" {
			impTokens, embTokens := 0, 0
			for _, tk := range Lex([]byte(src)).Tokens {
				if tk.Kind == Builtin {
					switch tk.Text {
					case "@import":
						impTokens++
					case "@embedFile":
						embTokens++
					}
				}
			}
			if impTokens != importRefs {
				t.Fatalf("@import tokens=%d, refs=%d: %+v", impTokens, importRefs, a.Imports)
			}
			if embTokens != embedRefs {
				t.Fatalf("@embedFile tokens=%d, refs=%d: %+v", embTokens, embedRefs, a.Imports)
			}
		}
	})
}

func TestFuzzSeeds(t *testing.T) {
	for _, s := range fuzzSeeds {
		Scan([]byte(s))
	}
}

const propertyBase = `const std = @import("std");
const math = @import("./math.zig");
const core = @import("core");
const dyn = @import(name);
const data = @embedFile("fixtures/a.json");
const c = @cImport({
    @cInclude("header.h");
});
const ml =
    \\@import("nope.zig")
    \\line two
;
const cstr = c"abc";
const ch = 'x';

test "basic" {
    _ = math;
}

test {
    _ = core;
}
`

// Property: inserting whitespace or Zig line comments between tokens must not change extracted imports or tests (only line numbers).
func TestCommentInsertionInvariant(t *testing.T) {
	want := Scan([]byte(propertyBase))
	if want.Uncertain || len(want.Imports) != 6 || want.Zig == nil || !want.Zig.HasTests {
		t.Fatalf("unexpected base scan: %+v", want)
	}
	lx := Lex([]byte(propertyBase))
	for _, tk := range lx.Tokens {
		for _, ins := range []string{" ", "\n", "// @import(\"fake.zig\");\n", "/// doc test \"fake\" {}\n"} {
			s := propertyBase[:tk.Start] + ins + propertyBase[tk.Start:]
			got := Scan([]byte(s))
			if got.Uncertain || len(got.Imports) != len(want.Imports) {
				t.Fatalf("insert %q at %d changed result:\n%+v\nvs\n%+v", ins, tk.Start, got, want)
			}
			for i := range got.Imports {
				g, w := got.Imports[i], want.Imports[i]
				g.Line, w.Line = 0, 0
				if g != w {
					t.Fatalf("insert %q at %d changed ref %d: %+v vs %+v", ins, tk.Start, i, g, w)
				}
			}
			if !reflect.DeepEqual(got.Zig, want.Zig) {
				t.Fatalf("insert %q at %d changed Zig metadata: %+v vs %+v", ins, tk.Start, got.Zig, want.Zig)
			}
		}
	}
}

func BenchmarkScan(b *testing.B) {
	src := []byte(strings.Repeat(propertyBase, 200))
	b.SetBytes(int64(len(src)))
	for i := 0; i < b.N; i++ {
		Scan(src)
	}
}
