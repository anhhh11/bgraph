package node_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/node"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

func selectChanged(t *testing.T, base map[string]string, editPath, editContent string) selector.Result {
	t.Helper()
	head := maps.Clone(base)
	head[editPath] = editContent
	res := selector.Run(context.Background(), selector.Input{
		Base:     "b",
		Head:     "h",
		BaseTree: tree.NewMapTree(base),
		HeadTree: tree.NewMapTree(head),
		Changed:  []selector.Changed{{Path: editPath, Status: 'M', OldMode: "100644", NewMode: "100644"}},
		Ecos:     []eco.Ecosystem{node.New(nil)},
		Scanner:  scancache.New(),
	})
	for _, w := range res.Selection.Widening {
		if w.Reason == model.ReasonUnreferenced {
			t.Fatalf("unexpected unreferenced_file widening (test setup must reference edited file): %+v", w)
		}
	}
	return res
}

func selectedUnits(res selector.Result) []string {
	out := make([]string, 0, len(res.Selection.Tests))
	for _, st := range res.Selection.Tests {
		out = append(out, st.Unit)
	}
	slices.Sort(out)
	return out
}

func TestBrokenTSConfigSelectsProjectTests(t *testing.T) {
	t.Run("malformed tsconfig", func(t *testing.T) {
		base := map[string]string{
			"app/package.json":        `{"name":"app","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
			"app/tsconfig.json":       `{"compilerOptions": {`,
			"app/src/util.ts":         `export const x = 1`,
			"app/src/consumer.ts":     `import { x } from "./util"; export const y = x`,
			"app/src/a.ts":            `import React from "react"`,
			"app/src/app.test.ts":     `export {}`,
			"other/package.json":      `{"name":"other","devDependencies":{"vitest":"1"}}`,
			"other/src/other.test.ts": `export {}`,
		}
		res := selectChanged(t, base, "app/src/util.ts", `export const x = 2`)
		got := selectedUnits(res)
		if !slices.Equal(got, []string{"app/src/app.test.ts"}) {
			t.Fatalf("selected = %v (scope=%s, widening=%+v), want [app/src/app.test.ts]", got, res.Selection.Scope, res.Selection.Widening)
		}
		if res.Selection.Scope != model.TierGraph {
			t.Fatalf("scope = %s, want graph", res.Selection.Scope)
		}
		if !res.Selection.Tests[0].Widened {
			t.Fatalf("expected Widened=true for broken-config selection, got %+v", res.Selection.Tests[0])
		}
		if !strings.Contains(strings.Join(res.Selection.Tests[0].Reasons, " "), "app/tsconfig.json") {
			t.Fatalf("expected reason mentioning app/tsconfig.json, got %v", res.Selection.Tests[0].Reasons)
		}
	})

	t.Run("missing relative extends with declared dep", func(t *testing.T) {
		base := map[string]string{
			"app/package.json":        `{"name":"app","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
			"app/tsconfig.json":       `{"extends":"./missing.json"}`,
			"app/src/util.ts":         `export const x = 1`,
			"app/src/consumer.ts":     `import { x } from "./util"; export const y = x`,
			"app/src/a.ts":            `import React from "react"`,
			"app/src/app.test.ts":     `export {}`,
			"other/package.json":      `{"name":"other","devDependencies":{"vitest":"1"}}`,
			"other/src/other.test.ts": `export {}`,
		}
		res := selectChanged(t, base, "app/src/util.ts", `export const x = 2`)
		got := selectedUnits(res)
		if !slices.Equal(got, []string{"app/src/app.test.ts"}) {
			t.Fatalf("selected = %v (scope=%s, widening=%+v), want [app/src/app.test.ts]", got, res.Selection.Scope, res.Selection.Widening)
		}
		if res.Selection.Scope != model.TierGraph {
			t.Fatalf("scope = %s, want graph", res.Selection.Scope)
		}
	})

	t.Run("broken root tsconfig without root package.json", func(t *testing.T) {
		base := map[string]string{
			"tsconfig.json":              `{"compilerOptions": {`,
			"packages/a/package.json":    `{"name":"a","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
			"packages/a/src/a.ts":        `import React from "react"`,
			"packages/a/src/util.ts":     `export const x = 1`,
			"packages/a/src/consumer.ts": `import { x } from "./util"; export const y = x`,
			"packages/a/src/a.test.ts":   `export {}`,
			"packages/b/package.json":    `{"name":"b","devDependencies":{"vitest":"1"}}`,
			"packages/b/src/b.test.ts":   `export {}`,
		}
		res := selectChanged(t, base, "packages/a/src/util.ts", `export const x = 2`)
		got := selectedUnits(res)
		want := []string{"packages/a/src/a.test.ts", "packages/b/src/b.test.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("selected = %v, want %v", got, want)
		}
		if res.Selection.Scope != model.TierGraph {
			t.Fatalf("scope = %s, want graph", res.Selection.Scope)
		}
	})

	t.Run("nested sub-project inherits broken ancestor tsconfig", func(t *testing.T) {
		base := map[string]string{
			"packages/package.json":        `{"name":"pkgs"}`,
			"packages/tsconfig.json":       `{"compilerOptions": {`,
			"packages/sub/package.json":    `{"name":"sub","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
			"packages/sub/src/a.ts":        `import React from "react"`,
			"packages/sub/src/util.ts":     `export const x = 1`,
			"packages/sub/src/consumer.ts": `import { x } from "./util"; export const y = x`,
			"packages/sub/src/sub.test.ts": `export {}`,
			"unrelated/package.json":       `{"name":"unrelated","devDependencies":{"vitest":"1"}}`,
			"unrelated/src/unrel.test.ts":  `export {}`,
		}
		res := selectChanged(t, base, "packages/sub/src/util.ts", `export const x = 2`)
		got := selectedUnits(res)
		if !slices.Equal(got, []string{"packages/sub/src/sub.test.ts"}) {
			t.Fatalf("selected = %v, want [packages/sub/src/sub.test.ts]", got)
		}
		if res.Selection.Scope != model.TierGraph {
			t.Fatalf("scope = %s, want graph", res.Selection.Scope)
		}
	})
}

func TestBrokenPackageJSONSelectsProjectTests(t *testing.T) {
	base := map[string]string{
		"app/package.json":        `{"name": `,
		"app/src/util.ts":         `export const x = 1`,
		"app/src/consumer.ts":     `import { x } from "./util"; export const y = x`,
		"app/src/a.ts":            `import React from "react"`,
		"app/src/app.test.ts":     `export {}`,
		"other/package.json":      `{"name":"other","devDependencies":{"vitest":"1"}}`,
		"other/src/other.test.ts": `export {}`,
	}
	a, err := node.New(nil).Analyze(context.Background(), tree.NewMapTree(base), scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	pkgUnres := 0
	for _, u := range a.Unresolved {
		if u.File == "app/package.json" {
			pkgUnres++
		}
	}
	if pkgUnres != 1 {
		t.Fatalf("expected exactly 1 Unresolved for app/package.json, got %d (%+v)", pkgUnres, a.Unresolved)
	}

	res := selectChanged(t, base, "app/src/util.ts", `export const x = 2`)
	got := selectedUnits(res)
	if !slices.Equal(got, []string{"app/src/app.test.ts"}) {
		t.Fatalf("selected = %v (scope=%s, widening=%+v), want [app/src/app.test.ts]", got, res.Selection.Scope, res.Selection.Widening)
	}
	if !res.Selection.Tests[0].Widened {
		t.Fatalf("expected Widened=true, got %+v", res.Selection.Tests[0])
	}
	if res.Selection.Scope != model.TierGraph {
		t.Fatalf("expected graph scope via broken-config implicit edge, got %s", res.Selection.Scope)
	}
	if !strings.Contains(strings.Join(res.Selection.Tests[0].Reasons, " "), "app/package.json") {
		t.Fatalf("expected reason mentioning app/package.json, got %v", res.Selection.Tests[0].Reasons)
	}
}

// Nuxt/SvelteKit extend a generated, gitignored config (./.nuxt/tsconfig.json): not a broken config, so a change selects only
// the tests that reach it.
func TestGeneratedExtendsIsNotBroken(t *testing.T) {
	for _, ext := range []string{"./.nuxt/tsconfig.json", "./.svelte-kit/tsconfig.json", "../node_modules/@tsconfig/node18/tsconfig.json"} {
		t.Run(ext, func(t *testing.T) {
			base := map[string]string{
				"app/package.json":       `{"name":"app","dependencies":{"vue":"1"},"devDependencies":{"vitest":"1"}}`,
				"app/tsconfig.json":      `{"extends":"` + ext + `"}`,
				"app/src/util.ts":        `export const x = 1`,
				"app/src/consumer.ts":    `import { x } from "./util"; import Vue from "vue"; export const y = x`,
				"app/src/util.test.ts":   `import { y } from "./consumer"`,
				"app/src/other.test.ts":  `import Vue from "vue"`,
				"app/src/other2.test.ts": `export {}`,
			}
			res := selectChanged(t, base, "app/src/util.ts", `export const x = 2`)
			if got := selectedUnits(res); !slices.Equal(got, []string{"app/src/util.test.ts"}) {
				t.Fatalf("selected = %v (widening=%+v), want [app/src/util.test.ts]", got, res.Selection.Widening)
			}
		})
	}
}

// A broken tsconfig scopes its own directory, not the whole enclosing project: an intentionally malformed fixture config does
// not tie every test of the repo to it.
func TestBrokenNestedTSConfigScopesItsDirectory(t *testing.T) {
	base := map[string]string{
		"package.json": `{"name":"root","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
		"playground/tsconfig-load-error/has-error/tsconfig.json": `{"compilerOptions": {`,
		"playground/tsconfig-load-error/has-error/x.ts":          `import React from "react"`,
		"src/util.ts":       `export const x = 1`,
		"src/consumer.ts":   `import { x } from "./util"; export const y = x`,
		"src/util.test.ts":  `import { y } from "./consumer"`,
		"src/other.test.ts": `export {}`,
	}
	res := selectChanged(t, base, "src/util.ts", `export const x = 2`)
	if got := selectedUnits(res); !slices.Equal(got, []string{"src/util.test.ts"}) {
		t.Fatalf("selected = %v (widening=%+v), want [src/util.test.ts]", got, res.Selection.Widening)
	}
}

// A package.json with a UTF-8 BOM is valid (npm accepts it): not a broken manifest.
func TestPackageJSONWithBOM(t *testing.T) {
	base := map[string]string{
		"app/package.json":      "\xef\xbb\xbf" + `{"name":"app","devDependencies":{"vitest":"1"}}`,
		"app/src/util.ts":       `export const x = 1`,
		"app/src/consumer.ts":   `import { x } from "./util"; export const y = x`,
		"app/src/util.test.ts":  `import { y } from "./consumer"`,
		"app/src/other.test.ts": `export {}`,
	}
	a, err := node.New(nil).Analyze(context.Background(), tree.NewMapTree(base), scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range a.Unresolved {
		if u.File == "app/package.json" {
			t.Fatalf("BOM package.json reported unreadable: %+v", u)
		}
	}
	if len(a.Projects) != 1 || a.Projects[0].Name != "app" {
		t.Fatalf("projects = %+v, want app", a.Projects)
	}
	res := selectChanged(t, base, "app/src/util.ts", `export const x = 2`)
	if got := selectedUnits(res); !slices.Equal(got, []string{"app/src/util.test.ts"}) {
		t.Fatalf("selected = %v, want [app/src/util.test.ts]", got)
	}
}

// A shared base config with any file name, in another project, extended by pkg2/tsconfig.json: breaking or editing it selects
// pkg2's tests.
func TestSharedBaseConfigChangeSelectsExtenders(t *testing.T) {
	base := map[string]string{
		"configs/package.json": `{"name":"configs"}`,
		"configs/base.json":    `{"compilerOptions":{"strict":true}}`,
		"pkg2/package.json":    `{"name":"pkg2","dependencies":{"react":"1"},"devDependencies":{"vitest":"1"}}`,
		"pkg2/tsconfig.json":   `{"extends":"../configs/base.json"}`,
		"pkg2/src/a.ts":        `import React from "react"`,
		"pkg2/src/a.test.ts":   `export {}`,
		"other/package.json":   `{"name":"other","devDependencies":{"vitest":"1"}}`,
		"other/src/o.test.ts":  `export {}`,
	}
	for name, content := range map[string]string{
		"broken": `{"compilerOptions": {`,
		"edited": `{"compilerOptions":{"strict":false,"paths":{"~/*":["./*"]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			res := selectChanged(t, base, "configs/base.json", content)
			if got := selectedUnits(res); !slices.Equal(got, []string{"pkg2/src/a.test.ts"}) {
				t.Fatalf("selected = %v (widening=%+v), want [pkg2/src/a.test.ts]", got, res.Selection.Widening)
			}
		})
	}
}
