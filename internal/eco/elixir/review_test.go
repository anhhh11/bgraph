package elixir

import (
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/tree"
)

// Only top-level keys of the project keyword list are project settings: ex_doc's `docs: [deps: ...]` or a nested
// `test_paths` in a tool's options must not override them.
func TestParseMixExsTopLevelKeysOnly(t *testing.T) {
	src := `defmodule X.MixProject do
  use Mix.Project
  def project, do: [app: :x, version: "0.1.0", deps: deps(),
    docs: [deps: [phoenix: "https://hexdocs.pm/phoenix"], test_paths: ["nope"]],
    dialyzer: %{test_pattern: "nope"}]
  defp deps, do: [{:jason, "~> 1.4"}]
end
`
	p := parseMixExs(".", "mix.exs", []byte(src), nil)
	if p.opaque != "" {
		t.Fatalf("opaque: %s", p.opaque)
	}
	if p.app != "x" || !slices.Equal(p.testPaths, []string{"test"}) || p.testPattern != "*_test.exs" {
		t.Fatalf("project = app %q test_paths %v test_pattern %q", p.app, p.testPaths, p.testPattern)
	}
	if !p.hasExternalDeps {
		t.Errorf("deps() (jason) not read")
	}
}

// ClassifyChange loads each tree's Mix model once, however many files change.
func TestClassifyChangeLoadsRepoOncePerTree(t *testing.T) {
	files := map[string]string{
		"mix.exs":           "defmodule X.MixProject do\n  use Mix.Project\n  def project, do: [app: :x, deps: []]\nend\n",
		"test/a_test.exs":   "defmodule ATest do\nend\n",
		"test/b_test.exs":   "defmodule BTest do\nend\n",
		"config/config.exs": "import Config\n",
		"lib/x.ex":          "defmodule X do\nend\n",
	}
	base, head := tree.NewMapTree(files), tree.NewMapTree(files)
	before := repoLoads.Load()
	e := &Eco{}
	for _, f := range []string{"test/a_test.exs", "test/b_test.exs", "config/config.exs", "mix.exs"} {
		e.ClassifyChange(f, base, head, nil)
	}
	if n := repoLoads.Load() - before; n != 2 {
		t.Fatalf("repo models built %d times, want 2 (one per tree)", n)
	}
}
