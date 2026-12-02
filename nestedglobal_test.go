package bgraph

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

// nestedRepo: a repository whose children are monorepos themselves: a pnpm workspace (ui, app → ui), a go.work (common, svc-a →
// common, svc-b) and a Cargo workspace (core, cli → core), plus a root Makefile.
func nestedRepo(t *testing.T, toml string) string {
	files := map[string]string{
		"Makefile":                                     "all: ;\n",
		"apps/frontend/package.json":                   `{"name":"fe-root","private":true,"devDependencies":{"vitest":"^3.0.0"}}`,
		"apps/frontend/pnpm-workspace.yaml":            "packages:\n  - \"packages/*\"\n",
		"apps/frontend/packages/ui/package.json":       `{"name":"@fe/ui","version":"1.0.0","type":"module","main":"src/button.ts","devDependencies":{"vitest":"^3.0.0"}}`,
		"apps/frontend/packages/ui/src/button.ts":      "export const button = (s: string) => `<b>${s}</b>`;\n",
		"apps/frontend/packages/ui/src/button.test.ts": "import { button } from \"./button\";\nimport { test, expect } from \"vitest\";\ntest(\"b\", () => expect(button(\"x\")).toBe(\"<b>x</b>\"));\n",
		"apps/frontend/packages/app/package.json":      `{"name":"@fe/app","version":"1.0.0","type":"module","dependencies":{"@fe/ui":"workspace:*"},"devDependencies":{"vitest":"^3.0.0"}}`,
		"apps/frontend/packages/app/src/page.ts":       "import { button } from \"@fe/ui\";\nexport const page = () => button(\"home\");\n",
		"apps/frontend/packages/app/src/page.test.ts":  "import { page } from \"./page\";\nimport { test, expect } from \"vitest\";\ntest(\"p\", () => expect(page()).toContain(\"home\"));\n",
		"apps/backend/go.work":                         "go 1.22\n\nuse (\n\t./libs/common\n\t./svc-a\n\t./svc-b\n\t../shared\n)\n",
		"apps/backend/libs/common/go.mod":              "module example.com/common\n\ngo 1.22\n",
		"apps/backend/libs/common/common.go":           "package common\n\nfunc Hello() string { return \"hi\" }\n",
		"apps/backend/libs/common/common_test.go":      "package common\n\nimport \"testing\"\n\nfunc TestHello(t *testing.T) { _ = Hello() }\n",
		"apps/backend/svc-a/go.mod":                    "module example.com/svca\n\ngo 1.22\n\nrequire example.com/common v0.0.0\n",
		"apps/backend/svc-a/handler/h.go":              "package handler\n\nimport \"example.com/common\"\n\nfunc H() string { return common.Hello() }\n",
		"apps/backend/svc-a/handler/h_test.go":         "package handler\n\nimport \"testing\"\n\nfunc TestH(t *testing.T) { _ = H() }\n",
		"apps/backend/svc-b/go.mod":                    "module example.com/svcb\n\ngo 1.22\n",
		"apps/backend/svc-b/b.go":                      "package svcb\n\nfunc B() int { return 2 }\n",
		"apps/backend/svc-b/b_test.go":                 "package svcb\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { _ = B() }\n",
		"apps/shared/go.mod":                           "module example.com/shared\n\ngo 1.22\n",
		"apps/shared/s.go":                             "package shared\n\nfunc S() int { return 3 }\n",
		"apps/shared/s_test.go":                        "package shared\n\nimport \"testing\"\n\nfunc TestS(t *testing.T) { _ = S() }\n",
		"apps/engine/Cargo.toml":                       "[workspace]\nmembers = [\"core\", \"cli\"]\nresolver = \"2\"\n",
		"apps/engine/core/Cargo.toml":                  "[package]\nname = \"core\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"apps/engine/core/src/lib.rs":                  "pub fn add(a: i32, b: i32) -> i32 { a + b }\n#[cfg(test)]\nmod t { #[test] fn a() { assert_eq!(super::add(1,1),2); } }\n",
		"apps/engine/cli/Cargo.toml":                   "[package]\nname = \"cli\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore = { path = \"../core\" }\n",
		"apps/engine/cli/src/lib.rs":                   "pub fn run() -> i32 { core::add(2,3) }\n#[cfg(test)]\nmod t { #[test] fn r() { assert_eq!(super::run(),5); } }\n",
	}
	if toml != "" {
		files["bgraph.toml"] = toml
	}
	return testRepo(t, files)
}

func runnersOf(sel Selection) []string {
	var out []string
	for _, u := range sel.Tests {
		out = append(out, u.Runner+"@"+u.Project)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestNestedGlobalInputsSubtree(t *testing.T) {
	const subtree = "[options]\nnested_global_inputs = \"subtree\"\n"
	tests := []struct {
		name string
		edit map[string]string
		want []string // runner@project; nil: full
	}{
		{"pnpm workspace file", map[string]string{"apps/frontend/pnpm-workspace.yaml": "packages:\n  - \"packages/*\"\n# x\n"},
			[]string{"vitest@apps/frontend/packages/app", "vitest@apps/frontend/packages/ui"}},
		{"go.work, with a module outside its directory", map[string]string{"apps/backend/go.work": "go 1.22\n\nuse (\n\t./libs/common\n\t./svc-a\n\t./svc-b\n\t../shared\n)\n// x\n"},
			[]string{"go@apps/backend/libs/common", "go@apps/backend/svc-a", "go@apps/backend/svc-b", "go@apps/shared"}},
		{"Dockerfile of one module", map[string]string{"apps/backend/svc-b/Dockerfile": "FROM scratch\n"},
			[]string{"go@apps/backend/svc-b"}},
		{"Dockerfile under a module's subdirectory: the module", map[string]string{"apps/backend/svc-a/handler/docker/Dockerfile": "FROM scratch\n"},
			[]string{"go@apps/backend/svc-a"}},
		{"directory without units", map[string]string{"deploy/x/compose.yaml": "services: {}\n"}, []string{}},
		{"root Makefile stays full", map[string]string{"Makefile": "all: ;\n# x\n"}, nil},
		{"nested CI file stays full", map[string]string{"apps/backend/svc-b/Jenkinsfile": "pipeline {}\n"}, nil},
	}
	defRoot, subRoot := nestedRepo(t, ""), nestedRepo(t, subtree)
	reset := func(root string) {
		for _, args := range [][]string{{"checkout", "-q", "--", "."}, {"clean", "-qfd"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			defer reset(defRoot)
			defer reset(subRoot)
			// Default mode: every global input is full.
			if def := selectWorktree(t, defRoot, tc.edit); def.Scope != model.TierFull {
				t.Fatalf("default mode: want full, got %s %v", def.Scope, runnersOf(def))
			}
			sel := selectWorktree(t, subRoot, tc.edit)
			if tc.want == nil {
				if sel.Scope != model.TierFull {
					t.Fatalf("want full, got %s %v", sel.Scope, runnersOf(sel))
				}
				return
			}
			got := runnersOf(sel)
			if got == nil {
				got = []string{}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v (%s), want %v; widenings %+v", got, sel.Scope, tc.want, sel.Widening)
			}
			scoped := false
			for _, w := range sel.Widening {
				if w.Reason == model.ReasonGlobalInput {
					scoped = w.Tier == model.TierModule && strings.Contains(w.Detail, "nested_global_inputs = subtree")
				}
			}
			if !scoped {
				t.Fatalf("no scoped global_input widening: %+v", sel.Widening)
			}
		})
	}
}
