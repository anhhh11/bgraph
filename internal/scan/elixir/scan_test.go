package elixir

import (
	"reflect"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func TestScanDirectivesAliasesModulesAndResources(t *testing.T) {
	src := `# Comment: alias Fake.Module
defmodule MyApp.Orders do
  @moduledoc """
  Example docstring:
  alias Not.An.Alias
  use Fake.Macro
  """
  @behaviour MyApp.Service
  @external_resource "priv/schema.json"

  alias MyApp.Core.{Math, Billing.Tax}
  alias MyApp.Legacy, as: Leg
  import MyApp.Helpers
  require MyApp.Macros
  use MyApp.Case, async: true

  defmodule Inner do
    def v, do: 1
  end

  def calc(x) do
    _ = ~r/alias Ignored.Mod/iu
    _ = ~s(hello #{Math.add(1, 2)})
    _ = ~S"""
    alias Also.Ignored
    """
    _ = 'charlist #{x}'
    _ = ?"
    _ = ?#
    _ = ?(
    _ = Application.compile_env(:my_app, :mode)
    _ = Math.add(x, 1)
    _ = Tax.rate()
    _ = Leg.run()
    _ = %MyApp.User{id: 1}
    Code.require_file("support/extra.exs", __DIR__)
    Module.concat([MyApp, DynamicMod])
  end

  def dynamic_dispatch(mod, fun) do
    _ = Module.concat(MyApp, mod)
    apply(mod, fun, [])
  end
end

defimpl MyApp.Printable, for: MyApp.User do
  def format(u), do: u
end
`
	got := Scan([]byte(src))
	if got.Uncertain {
		t.Fatalf("unexpected uncertain: %s", got.UncertainReason)
	}
	if got.Elixir == nil {
		t.Fatal("nil Elixir metadata")
	}
	wantMods := []string{"MyApp.Orders", "MyApp.Orders.Inner"}
	if !reflect.DeepEqual(got.Elixir.Modules, wantMods) {
		t.Fatalf("Modules = %v, want %v", got.Elixir.Modules, wantMods)
	}
	wantImpls := []model.ElixirImpl{{Protocol: "MyApp.Printable", For: "MyApp.User"}}
	if !reflect.DeepEqual(got.Elixir.Impls, wantImpls) {
		t.Fatalf("Impls = %+v, want %+v", got.Elixir.Impls, wantImpls)
	}
	if !got.Elixir.HasCompileEnv {
		t.Error("expected HasCompileEnv = true")
	}

	hasRef := func(kind model.ImportKind, spec string, dyn bool) bool {
		for _, r := range got.Imports {
			if r.Kind == kind && r.Spec == spec && r.Dynamic == dyn {
				return true
			}
		}
		return false
	}
	checks := []struct {
		kind model.ImportKind
		spec string
		dyn  bool
	}{
		{model.ImportElixirRef, "MyApp.Service", false},
		{model.ImportElixirResource, "priv/schema.json", false},
		{model.ImportElixirAlias, "MyApp.Core.Math", false},
		{model.ImportElixirAlias, "MyApp.Core.Billing.Tax", false},
		{model.ImportElixirAlias, "MyApp.Legacy", false},
		{model.ImportElixirImport, "MyApp.Helpers", false},
		{model.ImportElixirRequire, "MyApp.Macros", false},
		{model.ImportElixirUse, "MyApp.Case", false},
		{model.ImportElixirRef, "MyApp.Core.Math", false},
		{model.ImportElixirRef, "MyApp.Core.Billing.Tax", false},
		{model.ImportElixirRef, "MyApp.Legacy", false},
		{model.ImportElixirRef, "MyApp.User", false},
		{model.ImportElixirResource, "support/extra.exs", false},
		{model.ImportElixirRef, "MyApp.DynamicMod", false},
		{model.ImportElixirDynamic, "Module.concat", true},
		{model.ImportElixirDynamic, "apply", true},
		{model.ImportElixirRef, "MyApp.Printable", false},
	}
	for _, c := range checks {
		if !hasRef(c.kind, c.spec, c.dyn) {
			t.Errorf("missing expected ref (%s, %q, dyn=%v) in %+v", c.kind, c.spec, c.dyn, got.Imports)
		}
	}
	// Must NOT pick up modules inside comments, docstrings, or sigils.
	for _, bad := range []string{"Fake.Module", "Not.An.Alias", "Fake.Macro", "Ignored.Mod", "Also.Ignored"} {
		for _, r := range got.Imports {
			if r.Spec == bad {
				t.Errorf("unexpected ref from comment/string/sigil: %+v", r)
			}
		}
	}
}

func TestScanUncertain(t *testing.T) {
	cases := []struct {
		name string
		src  []byte
		want string
	}{
		{"unterminated string", []byte(`"abc`), "unterminated_string"},
		{"unterminated heredoc", []byte("\"\"\"\nabc"), "unterminated_heredoc"},
		{"unterminated sigil", []byte(`~r/abc`), "unterminated_sigil"},
		{"unbalanced open", []byte(`defmodule A do ( end`), "unbalanced_brackets"},
		{"unbalanced close", []byte(`defmodule A do ) end`), "unbalanced_brackets"},
		{"mismatched", []byte(`f(]`), "unbalanced_brackets"},
		{"binary nul", []byte("defmodule A do\x00end"), "binary_content"},
		{"invalid utf8", []byte("defmodule A do # \xff\xfe\nend"), "invalid_utf8"},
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

func TestScanScopedAliasesPathJoinAndMultilineDefimpl(t *testing.T) {
	src := `
defmodule ModA do
  alias MyApp.Alpha, as: Target
  @external_resource Path.join(__DIR__, "data.json")
  @external_resource Path.expand("../shared.txt", __DIR__)

  def run do
    children = [Worker, Target]
    Code.eval_file(Path.join([__DIR__, "sub", "helper.exs"]))
    children
  end
end

defmodule ModB do
  alias MyApp.Beta, as: Target
  defdelegate go(x),
    to: Target
end

defimpl MyApp.Render,
  for: [
    MyApp.User,
    MyApp.Admin
  ] do
  def render(x), do: x
end
`
	got := Scan([]byte(src))
	if got.Uncertain {
		t.Fatalf("unexpected uncertain: %s", got.UncertainReason)
	}
	wantMods := []string{"ModA", "ModB"}
	if !reflect.DeepEqual(got.Elixir.Modules, wantMods) {
		t.Fatalf("Modules = %v, want %v", got.Elixir.Modules, wantMods)
	}
	wantImpls := []model.ElixirImpl{
		{Protocol: "MyApp.Render", For: "MyApp.User"},
		{Protocol: "MyApp.Render", For: "MyApp.Admin"},
	}
	if !reflect.DeepEqual(got.Elixir.Impls, wantImpls) {
		t.Fatalf("Impls = %+v, want %+v", got.Elixir.Impls, wantImpls)
	}
	has := func(kind model.ImportKind, spec, suffix string) bool {
		for _, r := range got.Imports {
			if r.Kind == kind && r.Spec == spec && r.Suffix == suffix && !r.Dynamic {
				return true
			}
		}
		return false
	}
	for _, want := range []struct {
		k    model.ImportKind
		s, f string
	}{
		{model.ImportElixirResource, "data.json", "rel"},
		{model.ImportElixirResource, "../shared.txt", "rel"},
		{model.ImportElixirResource, "sub/helper.exs", "rel"},
		{model.ImportElixirRef, "Worker", ""},
		{model.ImportElixirRef, "MyApp.Alpha", ""},
		{model.ImportElixirRef, "MyApp.Beta", ""},
		{model.ImportElixirRef, "MyApp.User", ""},
		{model.ImportElixirRef, "MyApp.Admin", ""},
	} {
		if !has(want.k, want.s, want.f) {
			t.Errorf("missing (%s, %q, suffix=%q) in %+v", want.k, want.s, want.f, got.Imports)
		}
	}
}

func TestScanStringInterpolationAndEscapes(t *testing.T) {
	src := `
defmodule Demo.Template do
  alias Demo.Formatter, as: Fmt
  def render(u) do
    a = "Hello #{Fmt.format(u)}"
    b = "Escaped \#{Demo.Ignored.call()}"
    c = ~s(Nested #{"inner #{Demo.Deep.val()}"})
    d = ~S"Raw #{Demo.UppercaseSigilIgnored.val()}"
    {a, b, c, d}
  end
end
`
	got := Scan([]byte(src))
	if got.Uncertain {
		t.Fatalf("unexpected uncertain: %s", got.UncertainReason)
	}
	hasSpec := func(spec string) bool {
		for _, r := range got.Imports {
			if r.Spec == spec {
				return true
			}
		}
		return false
	}
	if !hasSpec("Demo.Formatter") {
		t.Errorf("expected Demo.Formatter from string interpolation in %+v", got.Imports)
	}
	if !hasSpec("Demo.Deep") {
		t.Errorf("expected Demo.Deep from nested sigil interpolation in %+v", got.Imports)
	}
	if hasSpec("Demo.Ignored") {
		t.Errorf("escaped interpolation should not emit Demo.Ignored: %+v", got.Imports)
	}
	if hasSpec("Demo.UppercaseSigilIgnored") {
		t.Errorf("uppercase ~S sigil should not interpolate: %+v", got.Imports)
	}
}
