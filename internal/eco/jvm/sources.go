package jvm

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/model"
	jvmscan "github.com/qxbao/bgraph/internal/scan/jvm"
	"github.com/qxbao/bgraph/internal/tree"
)

var foreignManifestNames = map[string]bool{
	"package.json":   true,
	"Cargo.toml":     true,
	"pyproject.toml": true,
	"setup.py":       true,
	"go.mod":         true,
	"composer.json":  true,
	"Gemfile":        true,
	"gems.rb":        true,
	"pubspec.yaml":   true,
	"Package.swift":  true,
	"CMakeLists.txt": true,
	"meson.build":    true,
}

func isJVMIndicatorFile(p string) bool {
	base := path.Base(p)
	switch base {
	case "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
		"build.sbt", "build.mill", "build.mill.scala", "build.sc":
		return true
	}
	switch path.Ext(p) {
	case ".java", ".kt", ".kts", ".scala", ".groovy", ".sbt", ".mill":
		return true
	}
	return false
}

// foreignSubtreeDirs returns directories that hold another ecosystem's manifest and contain no JVM source or build file
// anywhere below them, so root-level sbt/Mill projects do not claim independent frontend/polyglot subtrees.
func foreignSubtreeDirs(t tree.Tree) map[string]bool {
	foreign := map[string]bool{}
	jvmDirs := map[string]bool{}
	for _, f := range t.Files() {
		if skipFile(f) {
			continue
		}
		base := path.Base(f)
		if foreignManifestNames[base] || strings.HasSuffix(base, ".csproj") || strings.HasSuffix(base, ".fsproj") {
			d := path.Dir(f)
			if d != "." {
				foreign[d] = true
			}
		}
		if isJVMIndicatorFile(f) {
			for d := path.Dir(f); ; d = path.Dir(d) {
				if jvmDirs[d] {
					break
				}
				jvmDirs[d] = true
				if d == "." || d == "/" || d == "" {
					break
				}
			}
		}
	}
	for d := range foreign {
		if jvmDirs[d] {
			delete(foreign, d)
		}
	}
	return foreign
}

func scanScalaOrGroovy(t tree.Tree, sc eco.Scanner, p string) (model.ScanResult, bool) {
	ext := path.Ext(p)
	if ext != ".scala" && ext != ".groovy" {
		return model.ScanResult{}, false
	}
	if sc != nil {
		res, err := sc.Scan(t, p)
		if err == nil {
			return res, true
		}
	}
	raw, err := t.Read(p)
	if err != nil {
		return model.ScanResult{Uncertain: true, UncertainReason: "cannot read source file"}, true
	}
	if ext == ".scala" {
		return jvmscan.ScanScala(raw), true
	}
	return jvmscan.ScanGroovy(raw), true
}

// wireScannedSources scans .scala and .groovy files owned by JVM units, promoting Spock specifications to RoleTest,
// adding accurate test-source path-literal edges, and wiring exact intra-module and upstream-module package/type import edges.
func (b *builder) wireScannedSources(ctx context.Context, sc eco.Scanner, units []*unit, owners map[string][]*unit, nearOf map[string]func(string) string) error {
	if len(units) == 0 {
		return nil
	}
	// Precompute transitive reachability among module virtual nodes via EdgeProjectRef so cross-module file edges
	// never connect unrelated modules that happen to share a split package name.
	adj := map[string][]string{}
	for _, e := range b.a.Edges {
		if e.Kind == model.EdgeProjectRef {
			adj[e.From] = append(adj[e.From], e.To)
		}
	}
	canReach := map[string]map[string]bool{}
	for _, u := range units {
		if canReach[u.node] != nil {
			continue
		}
		vis := map[string]bool{u.node: true}
		q := []string{u.node}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			for _, nxt := range adj[cur] {
				if !vis[nxt] {
					vis[nxt] = true
					q = append(q, nxt)
				}
			}
		}
		canReach[u.node] = vis
	}
	// ownersReach: a unit owning fromFile reaches a unit owning toFile.
	ownersReach := func(fromFile, toFile string) bool {
		for _, uf := range owners[fromFile] {
			reach := canReach[uf.node]
			for _, ut := range owners[toFile] {
				if reach[ut.node] {
					return true
				}
			}
		}
		return false
	}
	allowedEdge := func(fromFile, toFile string) bool { return fromFile != toFile && ownersReach(fromFile, toFile) }

	type scannedFile struct {
		path string
		res  model.ScanResult
	}
	var scanned []scannedFile
	byType := map[string][]string{} // qualified "pkg.Type" -> files
	byPkg := map[string][]string{}  // dotted "pkg" -> main/test files declaring pkg

	files := slices.Clone(b.t.Files())
	for _, f := range files {
		us := owners[f]
		if len(us) == 0 {
			continue
		}
		ext := path.Ext(f)
		if ext != ".scala" && ext != ".groovy" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		res, ok := scanScalaOrGroovy(b.t, sc, f)
		if !ok {
			continue
		}
		if res.Uncertain {
			for _, u := range us {
				b.a.Unresolved = append(b.a.Unresolved, model.Unresolved{
					File:      f,
					Spec:      "*",
					Class:     model.UnresolvedUncertainScan,
					ScopeTier: model.TierModule,
					ScopeDir:  u.dir,
					Detail:    res.UncertainReason,
				})
			}
			continue
		}
		scanned = append(scanned, scannedFile{path: f, res: res})
		if res.JVM == nil {
			continue
		}
		if res.JVM.SpockSpec {
			b.a.Roles[f] = model.RoleTest
		}
		for _, tp := range res.JVM.Types {
			byType[tp] = append(byType[tp], f)
		}
		for _, pk := range res.JVM.Packages {
			byPkg[pk] = append(byPkg[pk], f)
		}
		// If f is a test source of an owning unit (a test source set, testFixtures included, as for .java/.kt; or a Spock spec), resolve
		// its scanned string literals against those units.
		if len(res.JVM.Strings) > 0 {
			byKind := map[string][]*unit{}
			for _, u := range us {
				byKind[u.kind] = append(byKind[u.kind], u)
			}
			for kind, kus := range byKind {
				rel := f
				if kus[0].dir != "." {
					rel = strings.TrimPrefix(f, kus[0].dir+"/")
				}
				if b.a.Roles[f] != model.RoleTest && !unitTestSource(kus, rel) {
					continue
				}
				if near := nearOf[kind]; near != nil {
					b.testLiteralsFromList(f, kus[0].dir, kus, near, res.JVM.Strings)
				}
			}
		}
	}

	// Same-package wiring goes through one virtual node per (package, owning units) group: a file depends on the group node and
	// the node on every main file of the group. allowedEdge only looks at the owners of both ends, so a group is allowed or not
	// as a whole, and the edges stay linear in the package size instead of quadratic. A group of one file keeps a direct edge.
	type pkgGroup struct {
		node    string
		rep     string
		targets []string
		wired   bool
	}
	pkgGroups := map[string][]*pkgGroup{}
	groupsOf := func(pk string) []*pkgGroup {
		if gs, ok := pkgGroups[pk]; ok {
			return gs
		}
		var gs []*pkgGroup
		byOwners := map[string]*pkgGroup{}
		for _, target := range byPkg[pk] {
			if b.a.Roles[target] == model.RoleTest {
				continue
			}
			ids := make([]string, 0, len(owners[target]))
			for _, u := range owners[target] {
				ids = append(ids, u.id)
			}
			slices.Sort(ids)
			key := strings.Join(ids, ",")
			g := byOwners[key]
			if g == nil {
				g = &pkgGroup{node: "<jvm-pkg:" + pk + "@" + key + ">", rep: target}
				byOwners[key] = g
				gs = append(gs, g)
			}
			g.targets = append(g.targets, target)
		}
		pkgGroups[pk] = gs
		return gs
	}
	// Wire file-to-file EdgeImport edges across same-package definitions (main sources) and explicit imports.
	for _, sf := range scanned {
		from := sf.path
		if sf.res.JVM != nil {
			// Same-package files in reachable/same module (e.g. FooSpec.scala using Foo.scala in package com.acme without explicit import).
			for _, pk := range sf.res.JVM.Packages {
				for _, g := range groupsOf(pk) {
					if len(g.targets) == 1 {
						if allowedEdge(from, g.rep) {
							b.edge(from, g.rep, model.EdgeImport, "package "+pk)
						}
						continue
					}
					if !ownersReach(from, g.rep) {
						continue
					}
					b.edge(from, g.node, model.EdgeImport, "package "+pk)
					if !g.wired {
						g.wired = true
						for _, target := range g.targets {
							b.edge(g.node, target, model.EdgeImport, "package "+pk)
						}
					}
				}
			}
		}
		for _, im := range sf.res.Imports {
			if im.Suffix == "*" {
				for _, target := range byPkg[im.Spec] {
					if allowedEdge(from, target) {
						b.edge(from, target, model.EdgeImport, im.Spec+".*")
					}
				}
				// `import obj._` / `import Companion.*` where `im.Spec` is a type/object rather than a package.
				for _, target := range byType[im.Spec] {
					if allowedEdge(from, target) {
						b.edge(from, target, model.EdgeImport, im.Spec+".*")
					}
				}
				continue
			}
			matchedType := false
			for _, target := range byType[im.Spec] {
				matchedType = true
				if allowedEdge(from, target) {
					b.edge(from, target, model.EdgeImport, im.Spec)
				}
			}
			if !matchedType {
				// Member import (`import a.b.Obj.method`) or Scala `package object`: check parent qualifier and package.
				if dot := strings.LastIndexByte(im.Spec, '.'); dot > 0 {
					for _, target := range byType[im.Spec[:dot]] {
						if allowedEdge(from, target) {
							b.edge(from, target, model.EdgeImport, im.Spec)
						}
					}
				}
				for _, target := range byPkg[im.Spec] {
					if allowedEdge(from, target) {
						b.edge(from, target, model.EdgeImport, im.Spec)
					}
				}
			}
		}
	}
	return nil
}

// foreignOutsideSrc: f is in a foreign subtree (foreignSubtreeDirs) that is not inside the source tree of its unit directory
// ud. A foreign directory whose path below ud has a src segment (core/src/main/resources/webapp, Mill's core/test/src/native)
// holds resources or native sources of the unit, so the unit keeps them; any other foreign ancestor excludes f.
func foreignOutsideSrc(f, ud string, foreign map[string]bool) bool {
	if len(foreign) == 0 {
		return false
	}
	for d := path.Dir(f); d != "." && d != "/" && d != "" && d != ud; d = path.Dir(d) {
		if !foreign[d] {
			continue
		}
		rel := d
		if ud != "." {
			rel = strings.TrimPrefix(d, ud+"/")
		}
		if !slices.Contains(strings.Split(rel, "/"), "src") {
			return true
		}
	}
	return false
}
