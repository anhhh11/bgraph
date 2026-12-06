package node_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/node"
	"github.com/qxbao/bgraph/internal/rules"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

const pnpm6L2Base = `lockfileVersion: '6.0'

patchedDependencies:
  lodash@4.17.21:
    hash: h1
    path: patches/lodash.patch

importers:
  packages/a:
    dependencies:
      ms:
        specifier: ^2.1.0
        version: 2.1.3
      lodash:
        specifier: ^4.17.21
        version: 4.17.21
      other:
        specifier: ^1.0.0
        version: 1.0.0

packages:
  /ms@2.1.3:
    resolution: {integrity: sha512-ms3}
    requiresBuild: false

  /ms@2.1.2:
    resolution: {integrity: sha512-ms2}
    requiresBuild: false

  /lodash@4.17.21:
    resolution: {integrity: sha512-lodash}
    requiresBuild: false

  /other@1.0.0:
    resolution: {integrity: sha512-other}
    requiresBuild: false
`

func TestLockfileL2CombinedDepAndPatchedDep(t *testing.T) {
	rf, err := rules.Parse(rules.FileName, []byte("[lockfile]\nlevel = \"L2\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	baseFiles := map[string]string{
		"pnpm-lock.yaml":            pnpm6L2Base,
		"packages/a/package.json":   `{"name":"a","dependencies":{"ms":"^2.1.0","lodash":"^4.17.21","other":"^1.0.0"},"devDependencies":{"vitest":"1.0.0"}}`,
		"packages/a/ms.test.ts":     `import ms from "ms"; export const x = ms`,
		"packages/a/lodash.test.ts": `import _ from "lodash"; export const y = _`,
		"packages/a/other.test.ts":  `import o from "other"; export const z = o`,
	}

	runLock := func(baseLock, headLock string) []string {
		base := maps.Clone(baseFiles)
		base["pnpm-lock.yaml"] = baseLock
		head := maps.Clone(baseFiles)
		head["pnpm-lock.yaml"] = headLock
		res := selector.Run(context.Background(), selector.Input{
			Base:     "b",
			Head:     "h",
			BaseTree: tree.NewMapTree(base),
			HeadTree: tree.NewMapTree(head),
			Changed:  []selector.Changed{{Path: "pnpm-lock.yaml", Status: 'M', OldMode: "100644", NewMode: "100644"}},
			Ecos:     []eco.Ecosystem{node.New(rf)},
			Scanner:  scancache.New(),
			Rules:    rf,
		})
		out := make([]string, 0, len(res.Selection.Tests))
		for _, st := range res.Selection.Tests {
			out = append(out, st.Unit)
		}
		slices.Sort(out)
		return out
	}

	t.Run("selects importers of both normal bumped dep and patched dep", func(t *testing.T) {
		headLock := strings.Replace(pnpm6L2Base, "        version: 2.1.3", "        version: 2.1.2", 1)
		headLock = strings.Replace(headLock, "    hash: h1", "    hash: h2", 1)
		got := runLock(pnpm6L2Base, headLock)
		want := []string{"packages/a/lodash.test.ts", "packages/a/ms.test.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("L2 selected = %v, want %v", got, want)
		}
	})

	t.Run("patched dep with hasBin falls back to L1 even when normal dep also changed", func(t *testing.T) {
		baseWithBin := strings.Replace(pnpm6L2Base,
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false",
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false\n    hasBin: true", 1)
		headWithBin := strings.Replace(baseWithBin, "        version: 2.1.3", "        version: 2.1.2", 1)
		headWithBin = strings.Replace(headWithBin, "    hash: h1", "    hash: h2", 1)
		got := runLock(baseWithBin, headWithBin)
		want := []string{"packages/a/lodash.test.ts", "packages/a/ms.test.ts", "packages/a/other.test.ts"}
		if !slices.Equal(got, want) {
			t.Fatalf("L2 fallback selected = %v, want %v", got, want)
		}
	})
}
