package lockfile

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
)

const pnpm9 = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true

importers:

  .:
    devDependencies:
      vitest:
        specifier: ^1.0.0
        version: 1.0.0

  packages/a:
    dependencies:
      b:
        specifier: workspace:*
        version: link:../b
      lodash:
        specifier: ^4
        version: 4.17.21

  packages/b:
    dependencies:
      ms:
        specifier: ^2
        version: 2.1.3

packages:

  lodash@4.17.21:
    resolution: {integrity: sha512-lodash}

  ms@2.1.3:
    resolution: {integrity: sha512-ms3}

  ms@2.1.2:
    resolution: {integrity: sha512-ms2}

  vitest@1.0.0:
    resolution: {integrity: sha512-vitest}
    hasBin: true

snapshots:

  lodash@4.17.21: {}

  ms@2.1.3: {}

  ms@2.1.2: {}

  vitest@1.0.0:
    dependencies:
      ms: 2.1.2
`

func mustParse(t *testing.T, name, dir, data string) *Graph {
	t.Helper()
	g, err := Parse(name, dir, []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestPnpmWorkspaceClosure(t *testing.T) {
	base := mustParse(t, "pnpm-lock.yaml", ".", pnpm9)
	if got := len(base.Projects); got != 3 {
		t.Fatalf("projects = %d", got)
	}
	// ms of packages/b bumped: b changes, and a (which links b) too; the root does not.
	head := mustParse(t, "pnpm-lock.yaml", ".", strings.Replace(pnpm9, "        version: 2.1.3", "        version: 2.1.2", 1))
	d, err := Compare(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ChangedProjects(); !slices.Equal(got, []string{"packages/a", "packages/b"}) {
		t.Fatalf("changed = %v", got)
	}
	if dc := d.DirectChanges("packages/a"); dc.Risky == "" {
		t.Fatalf("a link dependency change must not narrow: %+v", dc)
	}
	// lockfile version change → not comparable.
	other := mustParse(t, "pnpm-lock.yaml", ".", strings.Replace(pnpm9, "autoInstallPeers: true", "autoInstallPeers: false", 1))
	if _, err := Compare(base, other); err == nil {
		t.Fatal("settings change must not compare")
	}
}

// Recent pnpm writes an "env lockfile" (the package manager's pinned version) as a first YAML document; the project
// lockfile is the second document. Reading only the first document would see no project dependencies at all.
const pnpmEnvDoc = `---
lockfileVersion: '9.0'

importers:

  .:
    configDependencies: {}
    packageManagerDependencies:
      pnpm:
        specifier: 10.0.0
        version: 10.0.0

packages:

  pnpm@10.0.0:
    resolution: {integrity: sha512-pnpm}

snapshots:

  pnpm@10.0.0: {}

---
`

func TestPnpmEnvDocument(t *testing.T) {
	g := mustParse(t, "pnpm-lock.yaml", ".", pnpmEnvDoc+pnpm9)
	if got := len(g.Projects); got != 3 {
		t.Fatalf("projects = %d", got)
	}
	var got []string
	for _, id := range g.Packages(g.Projects["packages/a"]) {
		if n := g.Nodes[id]; n.Project == "" {
			got = append(got, n.Package+"@"+n.Version)
		}
	}
	if !slices.Equal(got, []string{"lodash@4.17.21", "ms@2.1.3"}) {
		t.Fatalf("closure of a = %v", got)
	}
	// A package manager version bump is outside the graph: not comparable.
	plain := mustParse(t, "pnpm-lock.yaml", ".", pnpm9)
	if _, err := Compare(plain, g); err == nil {
		t.Fatal("env lockfile change must not compare")
	}
	// An unknown first document is an error.
	if _, err := Parse("pnpm-lock.yaml", ".", []byte("---\nfoo: 1\n---\n"+pnpm9)); err == nil {
		t.Fatal("unknown multi-document layout must not parse")
	}
}

// A tarball dependency is keyed by its URL; its version is the recorded manifest version.
func TestPnpmTarballVersion(t *testing.T) {
	const url = "https://codeload.github.com/u/r/tar.gz/abc"
	data := strings.Replace(pnpm9, "        version: 4.17.21", "        version: "+url, 1)
	data = strings.Replace(data, "  lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}", "  lodash@"+url+":\n    resolution: {tarball: "+url+"}\n    version: 4.17.21", 1)
	data = strings.Replace(data, "  lodash@4.17.21: {}", "  lodash@"+url+": {}", 1)
	g := mustParse(t, "pnpm-lock.yaml", ".", data)
	n := g.Nodes["pnpm:lodash@"+url]
	if n == nil || n.Package != "lodash" || n.Version != "4.17.21" || !n.Local {
		t.Fatalf("node = %+v", n)
	}
}

// A catalog bump is visible in the importers that use it: it is not a settings change.
func TestPnpmCatalogsNotExtra(t *testing.T) {
	cat := func(v string) string {
		return strings.Replace(pnpm9, "importers:", "catalogs:\n  default:\n    ms:\n      specifier: ^2\n      version: "+v+"\n\nimporters:", 1)
	}
	base := mustParse(t, "pnpm-lock.yaml", ".", cat("2.1.3"))
	head := mustParse(t, "pnpm-lock.yaml", ".", strings.Replace(cat("2.1.2"), "        version: 2.1.3", "        version: 2.1.2", 1))
	d, err := Compare(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ChangedProjects(); !slices.Equal(got, []string{"packages/a", "packages/b"}) {
		t.Fatalf("changed = %v", got)
	}
}

// Overrides only steer resolution: what they change is in the resolved graph, so they are not a settings change.
func TestPnpmOverridesCompared(t *testing.T) {
	ov := func(data, v string) string {
		return strings.Replace(data, "importers:", "overrides:\n  ms: "+v+"\n\nimporters:", 1)
	}
	base := mustParse(t, "pnpm-lock.yaml", ".", ov(pnpm9, "2.1.3"))
	// The override moves b's ms: b and a (which links b) change.
	head := mustParse(t, "pnpm-lock.yaml", ".", ov(strings.Replace(pnpm9, "        version: 2.1.3", "        version: 2.1.2", 1), "2.1.2"))
	d, err := Compare(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ChangedProjects(); !slices.Equal(got, []string{"packages/a", "packages/b"}) {
		t.Fatalf("changed = %v", got)
	}
	// An override that changes nothing that is installed selects nothing.
	same := mustParse(t, "pnpm-lock.yaml", ".", strings.Replace(ov(pnpm9, "2.1.3"), "  ms: 2.1.3\n", "  ms: 2.1.3\n  left-pad: 1.3.0\n", 1))
	if d, err := Compare(base, same); err != nil || len(d.Changed) != 0 {
		t.Fatalf("unused override: changed=%v err=%v", d, err)
	}
}

// pnpmPatched patches lodash@4.17.21 with hash h; patches is the patchedDependencies section.
func pnpmPatched(h, patches string) string {
	data := strings.Replace(pnpm9, "importers:", "patchedDependencies:\n"+patches+"\nimporters:", 1)
	data = strings.Replace(data, "        version: 4.17.21", "        version: 4.17.21(patch_hash="+h+")", 1)
	return strings.Replace(data, "  lodash@4.17.21: {}", "  lodash@4.17.21(patch_hash="+h+"): {}", 1)
}

func TestPnpmPatches(t *testing.T) {
	base := mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash@4.17.21: h1\n"))
	changed := func(t *testing.T, head string) []string {
		t.Helper()
		d, err := Compare(base, mustParse(t, "pnpm-lock.yaml", ".", head))
		if err != nil {
			t.Fatal(err)
		}
		if !d.Names["lodash"] {
			t.Errorf("names = %v", d.ChangedNames())
		}
		return d.ChangedProjects()
	}
	// A new patch hash: only the project that installs lodash.
	if got := changed(t, pnpmPatched("h2", "  lodash@4.17.21: h2\n")); !slices.Equal(got, []string{"packages/a"}) {
		t.Fatalf("hash changed: %v", got)
	}
	// The patch entry changes while the package keys do not (older {hash, path} form, path moved): still marked.
	old := mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash@4.17.21:\n    hash: h1\n    path: patches/lodash.patch\n"))
	d, err := Compare(old, mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash@4.17.21:\n    hash: h1\n    path: patches/x/lodash.patch\n")))
	if err != nil || !slices.Equal(d.ChangedProjects(), []string{"packages/a"}) {
		t.Fatalf("path moved: %v %v", d, err)
	}
	// Patch removed.
	if got := changed(t, pnpm9); !slices.Equal(got, []string{"packages/a"}) {
		t.Fatalf("patch removed: %v", got)
	}
	// A bare package name selects every version.
	bare := mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash: h1\n"))
	if d, err := Compare(bare, mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h2", "  lodash: h2\n"))); err != nil || !slices.Equal(d.ChangedProjects(), []string{"packages/a"}) {
		t.Fatalf("bare selector: %v %v", d, err)
	}
	// A range, or a selector that matches no package: not comparable.
	for _, sel := range []string{"lodash@^4.17.0", "lodash@4.17.20", "left-pad"} {
		b := mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash@4.17.21: h1\n  "+sel+": x1\n"))
		h := mustParse(t, "pnpm-lock.yaml", ".", pnpmPatched("h1", "  lodash@4.17.21: h1\n  "+sel+": x2\n"))
		var ie *IncomparableError
		if _, err := Compare(b, h); !errors.As(err, &ie) || !slices.Equal(ie.Reasons, []string{"patch selector"}) {
			t.Fatalf("%s: err = %v", sel, err)
		}
	}
	// An unchanged patch next to another change does not widen by itself.
	head := strings.Replace(pnpmPatched("h1", "  lodash@4.17.21: h1\n"), "        version: 2.1.3", "        version: 2.1.2", 1)
	if d, err := Compare(base, mustParse(t, "pnpm-lock.yaml", ".", head)); err != nil ||
		!slices.Equal(d.ChangedProjects(), []string{"packages/a", "packages/b"}) || d.Names["lodash"] {
		t.Fatalf("unchanged patch: %v %v", d, err)
	}
}

// Resolution settings, the env lockfile and other top-level keys stay incomparable, with the reason named.
func TestPnpmIncomparableReasons(t *testing.T) {
	base := mustParse(t, "pnpm-lock.yaml", ".", pnpm9)
	for _, c := range []struct {
		head string
		want []string
	}{
		{strings.Replace(pnpm9, "autoInstallPeers: true", "autoInstallPeers: false", 1), []string{"settings"}},
		{strings.Replace(pnpm9, "importers:", "pnpmfileChecksum: abc\n\nimporters:", 1), []string{"pnpmfileChecksum"}},
		{pnpmEnvDoc + pnpm9, []string{"<env lockfile>"}},
	} {
		var ie *IncomparableError
		if _, err := Compare(base, mustParse(t, "pnpm-lock.yaml", ".", c.head)); !errors.As(err, &ie) || !slices.Equal(ie.Reasons, c.want) {
			t.Errorf("err = %v, want reasons %v", err, c.want)
		}
	}
}

const npm3 = `{
  "name": "root", "lockfileVersion": 3, "requires": true,
  "packages": {
    "": {"name": "root", "workspaces": ["packages/*"], "devDependencies": {"jest": "^29"}},
    "node_modules/jest": {"version": "29.0.0", "integrity": "sha-jest", "dependencies": {"ms": "^2"}},
    "node_modules/ms": {"version": "2.1.3", "integrity": "sha-ms3"},
    "node_modules/a": {"resolved": "packages/a", "link": true},
    "packages/a": {"name": "a", "dependencies": {"ms": "^2.0.0", "left": "^1"}},
    "packages/a/node_modules/ms": {"version": "2.0.0", "integrity": "sha-ms0"},
    "node_modules/left": {"version": "1.0.0", "integrity": "sha-left"}
  }
}`

func TestNpmHoisting(t *testing.T) {
	g := mustParse(t, "package-lock.json", "web", npm3)
	a, ok := g.Projects["web/packages/a"]
	if !ok {
		t.Fatalf("projects = %v", g.Projects)
	}
	var got []string
	for _, id := range g.Packages(a) {
		if n := g.Nodes[id]; n.Project == "" {
			got = append(got, n.Package+"@"+n.Version)
		}
	}
	if !slices.Equal(got, []string{"left@1.0.0", "ms@2.0.0"}) {
		t.Fatalf("closure of a = %v", got)
	}
	head := mustParse(t, "package-lock.json", "web", strings.Replace(npm3, `"sha-ms3"`, `"sha-ms3b"`, 1))
	d, err := Compare(g, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ChangedProjects(); !slices.Equal(got, []string{"web"}) {
		t.Fatalf("changed = %v", got)
	}
	if dc := d.DirectChanges("web"); dc.Risky != "" || !slices.Equal(dc.Deps, []string{"jest"}) {
		t.Fatalf("direct = %+v", dc)
	}
}

const cargo4 = `version = 4

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["core", "serde"]

[[package]]
name = "core"
version = "0.1.0"
dependencies = ["log"]

[[package]]
name = "tool"
version = "0.1.0"

[[package]]
name = "log"
version = "0.4.20"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "aaa"

[[package]]
name = "serde"
version = "1.0.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "bbb"
`

func TestCargoMembers(t *testing.T) {
	base := mustParse(t, "Cargo.lock", ".", cargo4)
	head := mustParse(t, "Cargo.lock", ".", strings.Replace(strings.Replace(cargo4, `"0.4.20"`, `"0.4.21"`, 1), `"aaa"`, `"ccc"`, 1))
	var changed []string
	for _, name := range []string{"app", "core", "tool"} {
		bk, ok1 := base.CargoProject(name)
		hk, ok2 := head.CargoProject(name)
		if !ok1 || !ok2 {
			t.Fatalf("%s not found", name)
		}
		if ClosureChanged(base, head, base.Projects[bk], head.Projects[hk]) {
			changed = append(changed, name)
		}
	}
	if !slices.Equal(changed, []string{"app", "core"}) {
		t.Fatalf("changed = %v", changed)
	}
	// A workspace crate with the same name and version as a registry crate: the reference without a source is the
	// path package, the registry one carries its source.
	dup := cargo4 + `
[[package]]
name = "core"
version = "0.1.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "ddd"
`
	dup = strings.Replace(dup, `dependencies = ["core", "serde"]`, `dependencies = ["core 0.1.0", "core 0.1.0 (registry+https://github.com/rust-lang/crates.io-index)", "serde"]`, 1)
	g := mustParse(t, "Cargo.lock", ".", dup)
	app := g.Nodes[g.Projects["app 0.1.0"]]
	if app.Deps["core 0.1.0"] != "cargo:core 0.1.0 " || app.Deps["core 0.1.0 (registry+https://github.com/rust-lang/crates.io-index)"] == "cargo:core 0.1.0 " {
		t.Fatalf("deps = %v", app.Deps)
	}
	if _, err := Parse("Cargo.lock", ".", []byte(strings.Replace(cargo4, "version = 4", "version = 2", 1))); err == nil {
		t.Fatal("version 2 must not parse")
	}
}

const pnpm6PatchedBase = `lockfileVersion: '6.0'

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
      wrapper:
        specifier: ^1.0.0
        version: 1.0.0
      untouched:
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

  /wrapper@1.0.0:
    resolution: {integrity: sha512-wrapper}
    requiresBuild: false
    dependencies:
      lodash: 4.17.21

  /untouched@1.0.0:
    resolution: {integrity: sha512-untouched}
    requiresBuild: false
`

func TestDirectChangesWithPatchedDependencies(t *testing.T) {
	patchHead := func(s string) string {
		s = strings.Replace(s, "        version: 2.1.3", "        version: 2.1.2", 1)
		return strings.Replace(s, "    hash: h1", "    hash: h2", 1)
	}

	t.Run("combined normal dep and patched dep (direct and transitive)", func(t *testing.T) {
		base := mustParse(t, "pnpm-lock.yaml", ".", pnpm6PatchedBase)
		head := mustParse(t, "pnpm-lock.yaml", ".", patchHead(pnpm6PatchedBase))
		d, err := Compare(base, head)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.ChangedProjects(); !slices.Equal(got, []string{"packages/a"}) {
			t.Fatalf("changed projects = %v, want [packages/a]", got)
		}
		dc := d.DirectChanges("packages/a")
		if dc.Risky != "" {
			t.Fatalf("unexpected Risky: %q", dc.Risky)
		}
		wantDeps := []string{"lodash", "ms", "wrapper"}
		if !slices.Equal(dc.Deps, wantDeps) {
			t.Fatalf("DirectChanges.Deps = %v, want %v", dc.Deps, wantDeps)
		}
		if len(dc.Bins) != 0 {
			t.Fatalf("unexpected Bins: %v", dc.Bins)
		}
	})

	t.Run("patched dep with Bins is reported alongside normal dep", func(t *testing.T) {
		bYAML := strings.Replace(pnpm6PatchedBase,
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false",
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false\n    hasBin: true", 1)
		base := mustParse(t, "pnpm-lock.yaml", ".", bYAML)
		head := mustParse(t, "pnpm-lock.yaml", ".", patchHead(bYAML))
		d, err := Compare(base, head)
		if err != nil {
			t.Fatal(err)
		}
		dc := d.DirectChanges("packages/a")
		if dc.Risky != "" {
			t.Fatalf("unexpected Risky: %q", dc.Risky)
		}
		if !slices.Equal(dc.Bins, []string{"*"}) {
			t.Fatalf("DirectChanges.Bins = %v, want [*]", dc.Bins)
		}
	})

	t.Run("patched dep with install scripts marks Risky alongside normal dep", func(t *testing.T) {
		bYAML := strings.Replace(pnpm6PatchedBase,
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false",
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: true", 1)
		base := mustParse(t, "pnpm-lock.yaml", ".", bYAML)
		head := mustParse(t, "pnpm-lock.yaml", ".", patchHead(bYAML))
		d, err := Compare(base, head)
		if err != nil {
			t.Fatal(err)
		}
		dc := d.DirectChanges("packages/a")
		if !strings.Contains(dc.Risky, "install scripts") || !strings.Contains(dc.Risky, "lodash") {
			t.Fatalf("DirectChanges.Risky = %q, want install scripts mentioning lodash", dc.Risky)
		}
	})

	t.Run("patched dep with peer dependencies marks Risky alongside normal dep", func(t *testing.T) {
		bYAML := strings.Replace(pnpm6PatchedBase,
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false",
			"  /lodash@4.17.21:\n    resolution: {integrity: sha512-lodash}\n    requiresBuild: false\n    peerDependencies:\n      react: '^18.0.0'", 1)
		base := mustParse(t, "pnpm-lock.yaml", ".", bYAML)
		head := mustParse(t, "pnpm-lock.yaml", ".", patchHead(bYAML))
		d, err := Compare(base, head)
		if err != nil {
			t.Fatal(err)
		}
		dc := d.DirectChanges("packages/a")
		if !strings.Contains(dc.Risky, "peer dependencies") || !strings.Contains(dc.Risky, "lodash") {
			t.Fatalf("DirectChanges.Risky = %q, want peer dependencies mentioning lodash", dc.Risky)
		}
	})
}

func makeGraph(nodes ...*Node) *Graph {
	g := &Graph{Format: FormatNpm, Version: "3", Nodes: make(map[string]*Node, len(nodes)), Projects: map[string]string{}}
	for _, n := range nodes {
		g.Nodes[n.ID] = n
		if n.Project != "" {
			g.Projects[n.Project] = n.ID
		}
	}
	return g
}

func TestClosureHashMatchesLegacyClosure(t *testing.T) {
	checkPair := func(t *testing.T, name string, base, head *Graph, bid, hid string, wantChanged bool) {
		t.Helper()
		legacy := !maps.Equal(base.Closure(bid), head.Closure(hid))
		got := ClosureChanged(base, head, bid, hid)
		if legacy != wantChanged {
			t.Fatalf("%s: legacy ClosureChanged = %v, want %v", name, legacy, wantChanged)
		}
		if got != legacy {
			t.Fatalf("%s: ClosureChanged = %v, legacy = %v", name, got, legacy)
		}
	}

	// 1. Diamond with renamed internal node IDs (identical Idents and edges).
	dBase := makeGraph(
		&Node{ID: "p", Ident: "P", Deps: map[string]string{"a": "a", "b": "b"}},
		&Node{ID: "a", Ident: "A", Deps: map[string]string{"c": "c"}},
		&Node{ID: "b", Ident: "B", Deps: map[string]string{"c": "c"}},
		&Node{ID: "c", Ident: "C"},
	)
	dHeadSame := makeGraph(
		&Node{ID: "p2", Ident: "P", Deps: map[string]string{"a": "a2", "b": "b2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "b2", Ident: "B", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "c2", Ident: "C"},
	)
	dHeadDiff := makeGraph(
		&Node{ID: "p2", Ident: "P", Deps: map[string]string{"a": "a2", "b": "b2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "b2", Ident: "B", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "c2", Ident: "C-v2"},
	)
	checkPair(t, "diamond renamed IDs equal", dBase, dHeadSame, "p", "p2", false)
	checkPair(t, "diamond leaf changed", dBase, dHeadDiff, "p", "p2", true)

	// 2. Self-loop vs acyclic leaf.
	selfLoop := makeGraph(&Node{ID: "a", Ident: "A", Deps: map[string]string{"self": "a"}})
	noLoop := makeGraph(&Node{ID: "a", Ident: "A"})
	checkPair(t, "self-loop vs leaf", selfLoop, noLoop, "a", "a", true)
	checkPair(t, "self-loop equal", selfLoop, makeGraph(&Node{ID: "x", Ident: "A", Deps: map[string]string{"self": "x"}}), "a", "x", false)

	// 3. Multi-node cycle (SCC) with outgoing leaf, entry-point swap, and renamed IDs.
	cBase := makeGraph(
		&Node{ID: "r", Ident: "R", Deps: map[string]string{"entry": "a"}},
		&Node{ID: "a", Ident: "A", Deps: map[string]string{"next": "b", "leaf": "l"}},
		&Node{ID: "b", Ident: "B", Deps: map[string]string{"next": "c"}},
		&Node{ID: "c", Ident: "C", Deps: map[string]string{"next": "a"}},
		&Node{ID: "l", Ident: "L"},
	)
	cHeadSame := makeGraph(
		&Node{ID: "r2", Ident: "R", Deps: map[string]string{"entry": "a2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"next": "b2", "leaf": "l2"}},
		&Node{ID: "b2", Ident: "B", Deps: map[string]string{"next": "c2"}},
		&Node{ID: "c2", Ident: "C", Deps: map[string]string{"next": "a2"}},
		&Node{ID: "l2", Ident: "L"},
	)
	cHeadEntrySwap := makeGraph(
		&Node{ID: "r2", Ident: "R", Deps: map[string]string{"entry": "b2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"next": "b2", "leaf": "l2"}},
		&Node{ID: "b2", Ident: "B", Deps: map[string]string{"next": "c2"}},
		&Node{ID: "c2", Ident: "C", Deps: map[string]string{"next": "a2"}},
		&Node{ID: "l2", Ident: "L"},
	)
	cHeadLeafDiff := makeGraph(
		&Node{ID: "r2", Ident: "R", Deps: map[string]string{"entry": "a2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"next": "b2", "leaf": "l2"}},
		&Node{ID: "b2", Ident: "B", Deps: map[string]string{"next": "c2"}},
		&Node{ID: "c2", Ident: "C", Deps: map[string]string{"next": "a2"}},
		&Node{ID: "l2", Ident: "L2"},
	)
	checkPair(t, "3-cycle equal with renamed IDs", cBase, cHeadSame, "r", "r2", false)
	checkPair(t, "3-cycle SCC internal nodes equal", cBase, cHeadSame, "a", "b2", false)
	checkPair(t, "3-cycle entry swap detected from parent", cBase, cHeadEntrySwap, "r", "r2", true)
	checkPair(t, "3-cycle outgoing leaf changed", cBase, cHeadLeafDiff, "r", "r2", true)

	// 4. Dangling / missing target nodes.
	mBase := makeGraph(&Node{ID: "p", Ident: "P", Deps: map[string]string{"opt": MissingID("opt")}})
	mHeadSame := makeGraph(&Node{ID: "p", Ident: "P", Deps: map[string]string{"opt": MissingID("opt")}})
	mHeadDiff := makeGraph(&Node{ID: "p", Ident: "P", Deps: map[string]string{"opt": MissingID("opt2")}})
	checkPair(t, "missing target equal", mBase, mHeadSame, "p", "p", false)
	checkPair(t, "missing target changed", mBase, mHeadDiff, "p", "p", true)
	checkPair(t, "dangling root equal", mBase, mHeadSame, MissingID("x"), MissingID("x"), false)
	checkPair(t, "dangling root changed", mBase, mHeadSame, MissingID("x"), MissingID("y"), true)

	// 5. Randomized differential property test over unique-Ident cyclic & acyclic graphs.
	rng := rand.New(rand.NewPCG(42, 99))
	for trial := range 60 {
		const nNodes = 12
		base := &Graph{Format: FormatNpm, Version: "3", Nodes: map[string]*Node{}, Projects: map[string]string{}}
		head := &Graph{Format: FormatNpm, Version: "3", Nodes: map[string]*Node{}, Projects: map[string]string{}}
		for i := range nNodes {
			id := fmt.Sprintf("n%d", i)
			hid := fmt.Sprintf("h%d", i) // distinct Node.IDs on head to verify ID-invariance
			ident := fmt.Sprintf("pkg-%d@1.0.0", i)
			base.Nodes[id] = &Node{ID: id, Ident: ident, Deps: map[string]string{}}
			head.Nodes[hid] = &Node{ID: hid, Ident: ident, Deps: map[string]string{}}
		}
		for i := range nNodes {
			deg := rng.IntN(4)
			for e := range deg {
				dep := fmt.Sprintf("d%d", e)
				if rng.IntN(10) == 0 {
					m := MissingID(fmt.Sprintf("m%d", rng.IntN(3)))
					base.Nodes[fmt.Sprintf("n%d", i)].Deps[dep] = m
					head.Nodes[fmt.Sprintf("h%d", i)].Deps[dep] = m
					continue
				}
				to := rng.IntN(nNodes)
				base.Nodes[fmt.Sprintf("n%d", i)].Deps[dep] = fmt.Sprintf("n%d", to)
				head.Nodes[fmt.Sprintf("h%d", i)].Deps[dep] = fmt.Sprintf("h%d", to)
			}
		}
		// Apply a random mutation to head in half the trials.
		if trial%2 == 1 {
			switch rng.IntN(3) {
			case 0: // mutate one Ident
				k := fmt.Sprintf("h%d", rng.IntN(nNodes))
				head.Nodes[k].Ident += "-mut"
			case 1: // retarget or add one edge
				from := fmt.Sprintf("h%d", rng.IntN(nNodes))
				to := fmt.Sprintf("h%d", rng.IntN(nNodes))
				head.Nodes[from].Deps[fmt.Sprintf("d%d", rng.IntN(4))] = to
			case 2: // delete one edge if present
				from := fmt.Sprintf("h%d", rng.IntN(nNodes))
				for dep := range head.Nodes[from].Deps {
					delete(head.Nodes[from].Deps, dep)
					break
				}
			}
		}
		for i := range nNodes {
			bid, hid := fmt.Sprintf("n%d", i), fmt.Sprintf("h%d", i)
			legacy := !maps.Equal(base.Closure(bid), head.Closure(hid))
			got := ClosureChanged(base, head, bid, hid)
			if got != legacy {
				t.Fatalf("trial %d node %d: ClosureChanged=%v, legacy=%v", trial, i, got, legacy)
			}
		}
	}
}

func TestClosureHashConcurrent(t *testing.T) {
	base, head := syntheticMonorepoLockfile(10, 40)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range 10 {
				p := fmt.Sprintf("packages/p%02d", (i+w)%10)
				_ = ClosureChanged(base, head, base.Projects[p], head.Projects[p])
			}
		}(g)
	}
	wg.Wait()
}

func syntheticMonorepoLockfile(numProjects, numShared int) (*Graph, *Graph) {
	build := func(mutLeaf bool, patchHash string) *Graph {
		g := &Graph{
			Format:       FormatPnpm,
			Version:      "6.0",
			Nodes:        make(map[string]*Node, numProjects+numShared),
			Projects:     make(map[string]string, numProjects),
			Patches:      map[string]string{"pkg-5@1.0.0": patchHash},
			ScriptsKnown: true,
		}
		for i := range numShared {
			id := fmt.Sprintf("pkg-%d", i)
			ver := "1.0.0"
			if mutLeaf && i == numShared-1 {
				ver = "1.0.1"
			}
			n := &Node{
				ID:      id,
				Name:    id,
				Package: id,
				Version: ver,
				Ident:   fmt.Sprintf("pnpm %s@%s sha512-%s", id, ver, ver),
				Deps:    map[string]string{},
			}
			// Layered DAG with diamonds plus one small 2-cycle (nodes 10 <-> 11).
			for step := 1; step <= 3; step++ {
				if to := i + step*3; to < numShared {
					n.Deps[fmt.Sprintf("d%d", step)] = fmt.Sprintf("pkg-%d", to)
				}
			}
			if i == 10 && numShared > 11 {
				n.Deps["cyc"] = "pkg-11"
			}
			if i == 11 {
				n.Deps["cyc"] = "pkg-10"
			}
			g.Nodes[id] = n
		}
		for p := range numProjects {
			dir := fmt.Sprintf("packages/p%02d", p)
			pid := "proj:" + dir
			deps := make(map[string]string, 25)
			// Spread direct dependencies across the shared DAG so ~5 projects hit the mutated leaf.
			baseIdx := (p * 3) % max(1, numShared-25)
			for d := range 25 {
				idx := (baseIdx + d) % numShared
				if p >= 5 && idx == numShared-1 {
					idx = 0
				}
				depID := fmt.Sprintf("pkg-%d", idx)
				deps[depID] = depID
			}
			g.Nodes[pid] = &Node{ID: pid, Name: dir, Ident: "project " + dir, Project: dir, Local: true, Deps: deps}
			g.Projects[dir] = pid
		}
		return g
	}
	return build(false, "h1"), build(true, "h2")
}

func BenchmarkCompareDirectChanges(b *testing.B) {
	base, head := syntheticMonorepoLockfile(40, 150)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		// Reset memoized closure indices each iteration to measure cold per-commit Compare + DirectChanges cost.
		base.ResetClosures()
		head.ResetClosures()
		d, err := Compare(base, head)
		if err != nil {
			b.Fatal(err)
		}
		for _, pr := range d.ChangedProjects() {
			_ = d.DirectChanges(pr)
		}
	}
}

// Two copies of one package (same Ident) whose children swap: the set comparison sees the same packages and edges, the
// structural comparison sees each copy depend on another version. The structural result is the intended one: the copy
// that P imports now loads c@1.2.
func TestClosureStructuralDuplicateIdents(t *testing.T) {
	base := makeGraph(
		&Node{ID: "p", Ident: "P", Project: ".", Deps: map[string]string{"a": "a", "x": "x"}},
		&Node{ID: "a", Ident: "A", Deps: map[string]string{"c": "c1"}},
		&Node{ID: "x", Ident: "X", Deps: map[string]string{"a": "a2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "c1", Ident: "C@1.0"},
		&Node{ID: "c2", Ident: "C@1.2"},
	)
	head := makeGraph(
		&Node{ID: "p", Ident: "P", Project: ".", Deps: map[string]string{"a": "a", "x": "x"}},
		&Node{ID: "a", Ident: "A", Deps: map[string]string{"c": "c2"}},
		&Node{ID: "x", Ident: "X", Deps: map[string]string{"a": "a2"}},
		&Node{ID: "a2", Ident: "A", Deps: map[string]string{"c": "c1"}},
		&Node{ID: "c1", Ident: "C@1.0"},
		&Node{ID: "c2", Ident: "C@1.2"},
	)
	if !maps.Equal(base.Closure("p"), head.Closure("p")) {
		t.Fatal("fixture: the Closure sets should be equal")
	}
	if !ClosureChanged(base, head, "p", "p") {
		t.Fatal("ClosureChanged = false, want true: the copy of A that P imports now depends on C@1.2")
	}
	if !ClosureChanged(base, head, "a", "a") {
		t.Fatal("ClosureChanged(a) = false, want true")
	}
	if ClosureChanged(base, head, "c1", "c1") {
		t.Fatal("ClosureChanged(c1) = true, want false")
	}
	d, err := Compare(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.ChangedProjects(); !slices.Equal(got, []string{"."}) {
		t.Fatalf("ChangedProjects = %v, want [.]", got)
	}
	if dc := d.DirectChanges("."); !slices.Contains(dc.Deps, "a") || !slices.Contains(dc.Deps, "x") {
		t.Fatalf("DirectChanges.Deps = %v, want a and x", dc.Deps)
	}
}

// A Graph modified after a comparison keeps its memoized hashes until ResetClosures.
func TestResetClosures(t *testing.T) {
	base := makeGraph(&Node{ID: "p", Ident: "P", Deps: map[string]string{"c": "c"}}, &Node{ID: "c", Ident: "C@1"})
	head := makeGraph(&Node{ID: "p", Ident: "P", Deps: map[string]string{"c": "c"}}, &Node{ID: "c", Ident: "C@1"})
	if ClosureChanged(base, head, "p", "p") {
		t.Fatal("equal graphs reported changed")
	}
	head.Nodes["c"].Ident = "C@2"
	head.ResetClosures()
	if !ClosureChanged(base, head, "p", "p") {
		t.Fatal("after ResetClosures the modified graph should compare changed")
	}
}
