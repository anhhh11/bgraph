package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestComputedRunnerConfigOrder(t *testing.T) {
	projects := []string{"packages/a", "packages/b", "packages/c", "packages/d"}
	files := map[string]string{}
	for _, p := range projects {
		files[p+"/package.json"] = `{"devDependencies":{"vitest":"1.0.0"}}`
		files[p+"/vitest.config.ts"] = `export default { resolve: { alias: getAliases() } }`
		files[p+"/index.test.ts"] = `export {}`
	}
	tr := tree.NewMapTree(files)
	sc := scancache.New()
	for range 16 {
		a, err := New(nil).Analyze(t.Context(), tr, sc)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, u := range a.Unresolved {
			if strings.HasPrefix(u.Detail, model.ReasonConfigIsCode+": ") {
				got = append(got, u.ScopeDir)
			}
		}
		if !slices.Equal(got, projects) {
			t.Fatalf("computed config project order = %v, want %v", got, projects)
		}
	}
}

func TestPreindexedMocksAndProjectTests(t *testing.T) {
	files := map[string]string{
		"package.json":                           `{"name":"root","devDependencies":{"jest":"29.0.0"}}`,
		"__mocks__/fs-extra.ts":                  `export default {}`,
		"packages/a/package.json":                `{"name":"a","dependencies":{"axios":"1.0.0","@scope/pkg":"1.0.0"},"devDependencies":{"jest":"29.0.0"}}`,
		"packages/a/jest.config.json":            `{"roots":["<rootDir>/src"]}`,
		"packages/a/__mocks__/axios.ts":          `export default {}`,
		"packages/a/src/__mocks__/@scope/pkg.ts": `export default {}`,
		"packages/a/src/sub/__mocks__/helper.ts": `export const h = 1`,
		"packages/a/src/a.test.ts":               `import axios from "axios"; import p from "@scope/pkg"; export { axios, p }`,
		"packages/b/package.json":                `{"name":"b","devDependencies":{"vitest":"1.0.0"}}`,
		"packages/b/b.test.ts":                   `export {}`,
	}
	a, err := New(nil).Analyze(t.Context(), tree.NewMapTree(files), scancache.New())
	if err != nil {
		t.Fatal(err)
	}
	hasEdge := func(from, to string, kind model.EdgeKind) bool {
		for _, e := range a.Edges {
			if e.From == from && e.To == to && e.Kind == kind {
				return true
			}
		}
		return false
	}
	// Jest root mocks resolved from both <project>/__mocks__ and <roots>/__mocks__.
	if !hasEdge("packages/a/src/a.test.ts", "packages/a/__mocks__/axios.ts", model.EdgeMock) {
		t.Fatalf("missing jest root mock edge for axios: %+v", a.Edges)
	}
	if !hasEdge("packages/a/src/a.test.ts", "packages/a/src/__mocks__/@scope/pkg.ts", model.EdgeMock) {
		t.Fatalf("missing jest roots mock edge for @scope/pkg: %+v", a.Edges)
	}
	// Adjacent __mocks__ attached as implicit dependency of tests in packages/a, not packages/b.
	if !hasEdge("packages/a/src/a.test.ts", "packages/a/src/sub/__mocks__/helper.ts", model.EdgeImplicit) {
		t.Fatalf("missing implicit __mocks__ edge in packages/a")
	}
	if hasEdge("packages/b/b.test.ts", "packages/a/src/sub/__mocks__/helper.ts", model.EdgeImplicit) {
		t.Fatalf("unexpected cross-project __mocks__ edge into packages/b")
	}
	// Root __mocks__ attaches to every test in the repo (dir == ".").
	if !hasEdge("packages/b/b.test.ts", "__mocks__/fs-extra.ts", model.EdgeImplicit) {
		t.Fatalf("missing root __mocks__ edge for packages/b/b.test.ts")
	}
}
