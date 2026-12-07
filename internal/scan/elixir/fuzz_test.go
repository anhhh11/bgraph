package elixir

import (
	"reflect"
	"strings"
	"testing"
)

var fuzzSeeds = []string{
	`defmodule MyApp.A do alias MyApp.{B, C.D}; import MyApp.E; require MyApp.F; use MyApp.G; B.run() end`,
	`defprotocol P do def x(v) end; defimpl P, for: [MyApp.X, MyApp.Y] do def x(v), do: v end`,
	`@external_resource "priv/a.txt"; @behaviour MyApp.Beh; Code.require_file("a.exs", __DIR__); Module.concat([A, b])`,
	`apply(mod, :f, []); apply(MyApp.S, :f, []); Code.eval_string("1")`,
	`~r/foo\/bar/iu ~s(a #{x("b")} c) ~S"""heredoc""" ~W(a b c)a :"atom" :ok ?" ?# ?( ?\\`,
	"\"\"\"\ndoc #{1 + 2}\n\"\"\"\n'''\nchar heredoc\n'''\n",
	`"unterminated`, `"""unterminated`, `~r/unterminated`, `(((`, `)))`, `{[(}])`,
	"\xef\xbb\xbf# comment\n1_000 0xFF 1.5e-3\n",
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
		for _, r := range a.Imports {
			if r.Line < 1 || r.Line > maxLine {
				t.Fatalf("line %d out of range [1,%d]: %+v", r.Line, maxLine, r)
			}
			if r.Kind == "" {
				t.Fatalf("empty kind: %+v", r)
			}
			if !r.Dynamic && r.Spec == "" {
				t.Fatalf("static ref without spec: %+v", r)
			}
		}
	})
}

func TestFuzzSeeds(t *testing.T) {
	for _, s := range fuzzSeeds {
		Scan([]byte(s))
	}
}

const propertyBase = `defmodule MyApp.Core do
  @behaviour MyApp.Spec
  @external_resource "priv/data.txt"
  alias MyApp.{Math, Util}
  import MyApp.Helpers
  require MyApp.Macros
  use MyApp.Case

  def run(x) do
    _ = ~r/alias Fake.One/i
    _ = ?"
    Math.add(x, 1)
    Util.fmt(x)
    apply(x, :call, [])
  end
end
`

// Property: inserting whitespace or # line comments before tokens must not change extracted imports/modules (only line numbers).
func TestCommentInsertionInvariant(t *testing.T) {
	want := Scan([]byte(propertyBase))
	if want.Uncertain || len(want.Imports) < 8 || want.Elixir == nil || len(want.Elixir.Modules) != 1 {
		t.Fatalf("unexpected base scan: %+v", want)
	}
	lx := Lex([]byte(propertyBase))
	for _, tk := range lx.Tokens {
		if tk.Kind == Newline {
			continue
		}
		// Only insert single-line comments/spaces where a newline won't split a single-line Elixir directive.
		for _, ins := range []string{" ", "\t"} {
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
			if !reflect.DeepEqual(got.Elixir, want.Elixir) {
				t.Fatalf("insert %q at %d changed Elixir metadata: %+v vs %+v", ins, tk.Start, got.Elixir, want.Elixir)
			}
		}
	}
	// Inserting # comments at line starts must also be invariant.
	lines := strings.Split(propertyBase, "\n")
	for idx := range lines {
		mod := append([]string(nil), lines[:idx]...)
		mod = append(mod, "# alias Bogus.Mod\n# use Bogus.Macro")
		mod = append(mod, lines[idx:]...)
		got := Scan([]byte(strings.Join(mod, "\n")))
		if got.Uncertain || len(got.Imports) != len(want.Imports) {
			t.Fatalf("comment line at %d changed result:\n%+v\nvs\n%+v", idx, got, want)
		}
		for i := range got.Imports {
			g, w := got.Imports[i], want.Imports[i]
			g.Line, w.Line = 0, 0
			if g != w {
				t.Fatalf("comment line at %d changed ref %d: %+v vs %+v", idx, i, g, w)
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
