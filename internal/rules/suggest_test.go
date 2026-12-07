package rules

import (
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func TestSuggest(t *testing.T) {
	t.Run("stale_bgraph_toml_diagnostic", func(t *testing.T) {
		u := model.Unresolved{
			File:      FileName,
			Spec:      `[[dynamic]] #1 file = "app/loader.py"`,
			Class:     model.UnresolvedUnknown,
			ScopeTier: model.TierNone,
			Detail:    "[[dynamic]] matches no dynamic site",
		}
		if got := Suggest(u); got != "" {
			t.Fatalf("Suggest(stale bgraph.toml) = %q, want empty", got)
		}
	})

	t.Run("config_is_code", func(t *testing.T) {
		u := model.Unresolved{
			File:      "vitest.config.ts",
			Spec:      "vitest.config.ts: alias (computed)",
			Class:     model.UnresolvedDynamic,
			ScopeTier: model.TierModule,
			ScopeDir:  ".",
			Detail:    model.ReasonConfigIsCode + ": computed alias",
		}
		got := Suggest(u)
		if !strings.HasPrefix(got, "[[config]]\n") || !strings.Contains(got, `file = "vitest.config.ts"`) || !strings.Contains(got, `replaces = ["alias"]`) {
			t.Fatalf("Suggest(config_is_code) =\n%s", got)
		}
	})

	t.Run("python_dynamic_with_line", func(t *testing.T) {
		u := model.Unresolved{
			File:      "pkg/loader.py",
			Spec:      "importlib.import_module(name)",
			Class:     model.UnresolvedDynamic,
			Line:      42,
			ScopeTier: model.TierModule,
			ScopeDir:  ".",
		}
		got := Suggest(u)
		if !strings.HasPrefix(got, "[[dynamic]]\n") || !strings.Contains(got, `file = "pkg/loader.py"`) || !strings.Contains(got, "lines = [42]\n") {
			t.Fatalf("Suggest(python dynamic) =\n%s", got)
		}
	})

	t.Run("ruby_dynamic_and_shebang_exe", func(t *testing.T) {
		for _, u := range []model.Unresolved{
			{File: "lib/plugin.rb", Spec: "require name", Class: model.UnresolvedDynamic, Line: 9, ScopeTier: model.TierModule, ScopeDir: "."},
			{File: "bin/console", Spec: "load path", Class: model.UnresolvedDynamic, ScopeTier: model.TierModule, ScopeDir: ".", TriggerGlobs: []string{"**/*.rb"}},
		} {
			got := Suggest(u)
			if !strings.HasPrefix(got, "[[dynamic]]\n") || !strings.Contains(got, `file = "`+u.File+`"`) {
				t.Fatalf("Suggest(%s) =\n%s", u.File, got)
			}
		}
	})

	t.Run("non_python_ruby_dynamic_falls_back_to_rule", func(t *testing.T) {
		u := model.Unresolved{
			File:      "packages/web/src/lazy.ts",
			Spec:      "import(expr)",
			Class:     model.UnresolvedDynamic,
			Line:      12,
			ScopeTier: model.TierModule,
			ScopeDir:  "packages/web",
		}
		got := Suggest(u)
		if !strings.HasPrefix(got, "[[rule]]\n") || !strings.Contains(got, `paths = ["packages/web/src/lazy.ts"]`) || !strings.Contains(got, `affects = ["packages/web"]`) {
			t.Fatalf("Suggest(ts dynamic) =\n%s", got)
		}
	})

	t.Run("unknown_empty_scope_dir_defaults_to_dot", func(t *testing.T) {
		u := model.Unresolved{
			File:      "src/a.go",
			Spec:      "example.com/missing",
			Class:     model.UnresolvedUnknown,
			ScopeTier: model.TierFull,
			ScopeDir:  "",
		}
		got := Suggest(u)
		if !strings.Contains(got, `affects = ["."]`) {
			t.Fatalf("Suggest(empty ScopeDir) =\n%s", got)
		}
	})
}
