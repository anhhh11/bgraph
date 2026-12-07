package elixir

import (
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func refSpecs(res model.ScanResult, kind model.ImportKind) []string {
	var out []string
	for _, r := range res.Imports {
		if r.Kind == kind && !r.Dynamic {
			out = append(out, r.Spec)
		}
	}
	return out
}

func dynamicSpecs(res model.ScanResult) []string {
	var out []string
	for _, r := range res.Imports {
		if r.Kind == model.ImportElixirDynamic {
			out = append(out, r.Spec)
		}
	}
	return out
}

// `__MODULE__.Child` (call or struct) names a module below the current one.
func TestScanModuleRelativeRefs(t *testing.T) {
	res := Scan([]byte(`defmodule MyApp.Accounts do
  def f(x), do: __MODULE__.User.changeset(x)
  def g, do: %__MODULE__.State{}
  def h, do: __MODULE__.helper()
end
`))
	got := refSpecs(res, model.ImportElixirRef)
	for _, want := range []string{"MyApp.Accounts.User", "MyApp.Accounts.State"} {
		if !slices.Contains(got, want) {
			t.Errorf("refs %v: missing %s", got, want)
		}
	}
	if slices.Contains(got, "MyApp.Accounts") {
		t.Errorf("bare __MODULE__ must not be a reference: %v", got)
	}
}

// A predicate call inside an interpolation (`#{u.admin?}`) is not a character literal: the string ends normally and the
// rest of the file is scanned.
func TestScanInterpolatedPredicate(t *testing.T) {
	res := Scan([]byte(`defmodule MyApp.Show do
  def f(u), do: "admin: #{u.admin?}"
  def g, do: MyApp.Other.x()
end
`))
	if res.Uncertain {
		t.Fatalf("uncertain: %s", res.UncertainReason)
	}
	if !slices.Contains(refSpecs(res, model.ImportElixirRef), "MyApp.Other") {
		t.Errorf("refs %v: MyApp.Other lost after the interpolation", refSpecs(res, model.ImportElixirRef))
	}
	// A real character literal still works inside an interpolation.
	if res := Scan([]byte(`def f, do: "#{?}}"` + "\n")); res.Uncertain {
		t.Errorf("?} char literal: uncertain %s", res.UncertainReason)
	}
}

// A nested module sees the enclosing module's aliases, and its own short name is an alias in the enclosing module.
func TestScanNestedModuleAliases(t *testing.T) {
	res := Scan([]byte(`defmodule MyApp.Outer do
  alias MyApp.Accounts
  defmodule Inner do
    def f, do: Accounts.User.new()
  end
  defmodule Inline, do: def(g, do: Accounts.Token.new())
  def h, do: Inner.f()
end
`))
	got := refSpecs(res, model.ImportElixirRef)
	for _, want := range []string{"MyApp.Accounts.User", "MyApp.Accounts.Token", "MyApp.Outer.Inner"} {
		if !slices.Contains(got, want) {
			t.Errorf("refs %v: missing %s", got, want)
		}
	}
	if slices.Contains(got, "Accounts.User") || slices.Contains(got, "Inner") {
		t.Errorf("unresolved short names leaked: %v", got)
	}
}

// A user module under a standard-library namespace (a Mix task) is kept; a bare standard-library root is not.
func TestScanStdlibNamespaceRefs(t *testing.T) {
	res := Scan([]byte(`defmodule MyApp.SeedTest do
  test "seed", do: Mix.Tasks.MyApp.Seed.run([]) && Enum.count([]) && Logger.info("x")
end
`))
	got := refSpecs(res, model.ImportElixirRef)
	if !slices.Contains(got, "Mix.Tasks.MyApp.Seed") {
		t.Errorf("refs %v: missing Mix.Tasks.MyApp.Seed", got)
	}
	if slices.Contains(got, "Enum") || slices.Contains(got, "Logger") {
		t.Errorf("bare stdlib roots kept: %v", got)
	}
}

// Calls on a runtime value (variable, function result, module attribute, access) are dynamic dispatch; static receivers
// and field access are not.
func TestScanDynamicReceiverCalls(t *testing.T) {
	res := Scan([]byte(`defmodule MyApp.Notifier do
  @adapter Application.compile_env(:my_app, :adapter)
  def a(mod), do: mod.run()
  def b(x), do: impl().send(x)
  def c, do: @adapter.call()
  def d(opts), do: opts[:mod].go()
  def e(user), do: user.name
  def f, do: MyApp.Mailer.deliver()
  def g, do: :crypto.hash(:sha256, "x")
  def h, do: __MODULE__.helper()
  def i(fun), do: fun.(1)
end
`))
	got := dynamicSpecs(res)
	want := []string{"mod.run", "(...).send", "@adapter.call", "[...].go"}
	if !slices.Equal(got, want) {
		t.Errorf("dynamic = %v, want %v", got, want)
	}
}
