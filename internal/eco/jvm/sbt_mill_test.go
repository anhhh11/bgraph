package jvm

import (
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestUnitIDRoundTripAllRunners(t *testing.T) {
	cases := []struct {
		kind, dir, path, wantID string
	}{
		{RunnerMaven, ".", "", "maven:."},
		{RunnerMaven, "core", "", "maven:core"},
		{RunnerGradle, ".", ":", "gradle::"},
		{RunnerGradle, ".", ":core:api", "gradle::core:api"},
		{RunnerGradle, "backend", ":core", "gradle:backend:core"},
		{RunnerSbt, ".", ":", "sbt::"},
		{RunnerSbt, ".", ":core", "sbt::core"},
		{RunnerSbt, "backend", ":api", "sbt:backend:api"},
		{RunnerMill, ".", ":", "mill::"},
		{RunnerMill, ".", ":core", "mill::core"},
		{RunnerMill, "backend", ":svc:api", "mill:backend:svc:api"},
	}
	for _, tc := range cases {
		id := UnitID(tc.kind, tc.dir, tc.path)
		if id != tc.wantID {
			t.Errorf("UnitID(%q, %q, %q) = %q, want %q", tc.kind, tc.dir, tc.path, id, tc.wantID)
		}
		gotKind, gotDir, gotPath, ok := ParseUnitID(id)
		if !ok || gotKind != tc.kind || gotDir != tc.dir || gotPath != tc.path {
			t.Errorf("ParseUnitID(%q) = (%q, %q, %q, %v), want (%q, %q, %q, true)",
				id, gotKind, gotDir, gotPath, ok, tc.kind, tc.dir, tc.path)
		}
	}
}

func TestSbtDiscoveryDependsOnAndScalaEdges(t *testing.T) {
	files := map[string]string{
		"project/build.properties": "sbt.version=1.10.2\n",
		"project/plugins.sbt":      `addSbtPlugin("org.scalameta" % "sbt-scalafmt" % "2.5.2")` + "\n",
		"build.sbt": `
ThisBuild / scalaVersion := "3.3.3"

lazy val root = (project in file("."))
  .aggregate(core, api, util)

lazy val core = (project in file("modules/core"))

lazy val api = project
  .in(file("modules/api"))
  .dependsOn(core % "compile->compile;test->test")

lazy val util = Project("util-id", file("modules/util"))
`,
		"modules/core/src/main/scala/Core.scala":   "package com.acme.core\ncase class Core(x: Int)\n",
		"modules/api/src/main/scala/Api.scala":     "package com.acme.api\nimport com.acme.core.Core\nclass Api(c: Core)\n",
		"modules/api/src/test/scala/ApiSpec.scala": "package com.acme.api\nclass ApiSpec { val p = \"../util/testdata/seed.json\"; val q = \"modules/util/testdata/seed2.json\" }\n",
		"modules/util/testdata/seed.json":          "{}\n",
		"modules/util/testdata/seed2.json":         "{}\n",
		"modules/util/src/main/scala/Util.scala":   "package com.acme.util\nobject Util\n",
		"web/package.json":                         `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`,
		"web/src/app.ts":                           "export const x = 1\n",
	}
	a := analyze(t, files)

	var ids []string
	for _, u := range a.Tests {
		ids = append(ids, u.ID)
	}
	slices.Sort(ids)
	wantIDs := []string{"sbt::api", "sbt::core", "sbt::root", "sbt::util-id"}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("sbt units = %v, want %v", ids, wantIDs)
	}
	if _, owned := a.Roles["web/src/app.ts"]; owned {
		t.Errorf("sbt root unit must not claim foreign Node subtree web/src/app.ts (role=%q)", a.Roles["web/src/app.ts"])
	}
	if a.Roles["modules/api/src/test/scala/ApiSpec.scala"] != model.RoleTest {
		t.Errorf("ApiSpec.scala role = %q, want RoleTest", a.Roles["modules/api/src/test/scala/ApiSpec.scala"])
	}

	hasEdge := func(from, to string, kind model.EdgeKind) bool {
		return slices.ContainsFunc(a.Edges, func(e model.Edge) bool {
			return e.From == from && e.To == to && e.Kind == kind
		})
	}
	if !hasEdge(Node("sbt::api"), Node("sbt::core"), model.EdgeProjectRef) {
		t.Errorf("missing sbt dependsOn edge sbt::api -> sbt::core in %+v", a.Edges)
	}
	if hasEdge(Node("sbt::root"), Node("sbt::core"), model.EdgeProjectRef) {
		t.Errorf("aggregate must not add code dependency edge sbt::root -> sbt::core")
	}
	// Exact cross-module & intra-module Scala file import edges + test literal edge
	if !hasEdge("modules/api/src/main/scala/Api.scala", "modules/core/src/main/scala/Core.scala", model.EdgeImport) {
		t.Errorf("missing Scala cross-module file import edge Api.scala -> Core.scala")
	}
	if !hasEdge("modules/api/src/test/scala/ApiSpec.scala", "modules/api/src/main/scala/Api.scala", model.EdgeImport) {
		t.Errorf("missing Scala same-package edge ApiSpec.scala -> Api.scala")
	}
	if !hasEdge(Node("sbt::api"), "modules/util/testdata/seed.json", model.EdgeInclude) {
		t.Errorf("missing Scala test path literal edge sbt::api -> modules/util/testdata/seed.json")
	}
	if !hasEdge(Node("sbt::api"), "modules/util/testdata/seed2.json", model.EdgeInclude) {
		t.Errorf("missing root-relative Scala test path literal edge sbt::api -> modules/util/testdata/seed2.json")
	}

	// ClassifyChange checks: comment-only build.sbt edit is harmless; real edit or project/plugins.sbt widens with Eco="jvm".
	e := New(nil)
	baseT := tree.NewMapTree(files)
	commentHead := map[string]string{}
	for k, v := range files {
		commentHead[k] = v
	}
	commentHead["build.sbt"] = "// added comment\n" + files["build.sbt"]
	if ws, claimed := e.ClassifyChange("build.sbt", baseT, tree.NewMapTree(commentHead), a); !claimed || len(ws) != 0 {
		t.Errorf("comment-only build.sbt change: claimed=%v ws=%+v", claimed, ws)
	}

	realHead := map[string]string{}
	for k, v := range files {
		realHead[k] = v
	}
	realHead["build.sbt"] = strings.Replace(files["build.sbt"], "3.3.3", "3.4.0", 1)
	ws, claimed := e.ClassifyChange("build.sbt", baseT, tree.NewMapTree(realHead), a)
	if !claimed || len(ws) != 1 || ws[0].Eco != Name || ws[0].Reason != model.ReasonManifestChanged {
		t.Errorf("real build.sbt change: claimed=%v ws=%+v", claimed, ws)
	}
}

func TestSbtOpaqueFailsClosed(t *testing.T) {
	a := analyze(t, map[string]string{
		"build.sbt":                `val dyn = List("a", "b").map(m => Project(m, file(m)))`,
		"a/src/main/scala/A.scala": "package a\nclass A\n",
	})
	if len(a.Unresolved) == 0 || a.Unresolved[0].Class != model.UnresolvedDynamic {
		t.Fatalf("expected UnresolvedDynamic on opaque build.sbt, got %+v", a.Unresolved)
	}
	if len(a.Tests) != 1 || a.Tests[0].ID != "sbt::" || !a.Tests[0].Whole {
		t.Fatalf("expected whole fallback root sbt:: unit, got %+v", a.Tests)
	}
}

func TestMillDiscoveryAndOpaqueFallback(t *testing.T) {
	a := analyze(t, map[string]string{
		"build.mill": `
import mill._, scalalib._

object core extends ScalaModule {
  object test extends ScalaTests
}

object app extends ScalaModule {
  def moduleDeps = Seq(core)
  object test extends ScalaTests
}
`,
		"core/src/Core.scala":        "package core\ncase class Core(v: Int)\n",
		"app/src/App.scala":          "package app\nimport core.Core\nclass App(c: Core)\n",
		"app/test/src/AppSpec.scala": "package app\nclass AppSpec\n",
	})
	var ids []string
	for _, u := range a.Tests {
		ids = append(ids, u.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"mill::app", "mill::core"}) {
		t.Fatalf("mill units = %v", ids)
	}
	if a.Roles["app/test/src/AppSpec.scala"] != model.RoleTest {
		t.Errorf("Mill test role = %q, want RoleTest", a.Roles["app/test/src/AppSpec.scala"])
	}
	hasProjEdge := slices.ContainsFunc(a.Edges, func(e model.Edge) bool {
		return e.From == Node("mill::app") && e.To == Node("mill::core") && e.Kind == model.EdgeProjectRef
	})
	if !hasProjEdge {
		t.Errorf("missing Mill moduleDeps edge mill::app -> mill::core")
	}

	// Cross[...] Mill build marks dynamic and creates Whole root fallback unit.
	opaque := analyze(t, map[string]string{
		"build.sc": "import mill._, scalalib._\nobject core extends Cross[CoreMod](\"2.13\", \"3.3\")\n",
	})
	if len(opaque.Unresolved) == 0 || len(opaque.Tests) == 0 || !opaque.Tests[0].Whole {
		t.Fatalf("expected opaque Mill fallback, got tests=%+v unresolved=%+v", opaque.Tests, opaque.Unresolved)
	}
}

func TestStrayScalaOrGroovyWithoutBuildIsNotClaimed(t *testing.T) {
	a := analyze(t, map[string]string{
		"scripts/helper.scala": "object Helper\n",
		"scripts/tool.groovy":  "println 'hi'\n",
		"package.json":         `{"name":"js-only"}`,
	})
	if len(a.Tests) != 0 || len(a.Projects) != 0 || len(a.Edges) != 0 {
		t.Fatalf("stray Scala/Groovy files without JVM build should produce empty JVM analysis, got %+v", a)
	}
}

func TestSbtParenChainSlashPathSubprojectScopeAndProjectDir(t *testing.T) {
	files := map[string]string{
		"project/build.properties": "sbt.version=1.10.2\n",
		"build.sbt": `
lazy val core = (project in file("modules") / "core")
lazy val api = (project.in(file("modules/api"))).dependsOn(core)
`,
		"modules/core/src/main/scala/Core.scala": "package com.acme.core\nclass Core\n",
		"modules/api/build.sbt":                  "scalacOptions += \"-Wunused\"\n",
		"modules/api/project/helper.txt":         "owned by subproject api, not meta-build\n",
		"modules/api/src/main/scala/Api.scala":   "package com.acme.api\nclass Api\n",
	}
	a := analyze(t, files)
	if len(a.Unresolved) != 0 {
		t.Fatalf("unexpected Unresolved: %+v", a.Unresolved)
	}

	byID := map[string]model.TestUnit{}
	for _, u := range a.Tests {
		byID[u.ID] = u
	}
	if byID["sbt::core"].Project != "modules/core" {
		t.Errorf("sbt::core dir = %q, want modules/core", byID["sbt::core"].Project)
	}
	if byID["sbt::api"].Project != "modules/api" {
		t.Errorf("sbt::api dir = %q, want modules/api", byID["sbt::api"].Project)
	}

	hasEdge := func(from, to string, kind model.EdgeKind) bool {
		return slices.ContainsFunc(a.Edges, func(e model.Edge) bool {
			return e.From == from && e.To == to && e.Kind == kind
		})
	}
	if !hasEdge(Node("sbt::api"), Node("sbt::core"), model.EdgeProjectRef) {
		t.Errorf("missing (project.in(...)).dependsOn(core) edge in %+v", a.Edges)
	}
	if !hasEdge(Node("sbt::api"), "modules/api/project/helper.txt", model.EdgeImplicit) {
		t.Errorf("subproject file modules/api/project/helper.txt must be owned by sbt::api")
	}

	// Subproject build.sbt: local setting is graph-only; ThisBuild / Global / inThisBuild widens to build scope.
	e := New(nil)
	baseT := tree.NewMapTree(files)

	localHead := map[string]string{}
	for k, v := range files {
		localHead[k] = v
	}
	localHead["modules/api/build.sbt"] = "scalacOptions += \"-Xlint\"\n"
	if ws, claimed := e.ClassifyChange("modules/api/build.sbt", baseT, tree.NewMapTree(localHead), a); !claimed || len(ws) != 0 {
		t.Errorf("local subproject build.sbt edit should be graph-handled: claimed=%v ws=%+v", claimed, ws)
	}

	globalHead := map[string]string{}
	for k, v := range files {
		globalHead[k] = v
	}
	globalHead["modules/api/build.sbt"] = "ThisBuild / scalacOptions += \"-Xfatal-warnings\"\n"
	if ws, claimed := e.ClassifyChange("modules/api/build.sbt", baseT, tree.NewMapTree(globalHead), a); !claimed || len(ws) != 1 {
		t.Errorf("subproject build.sbt touching ThisBuild must widen: claimed=%v ws=%+v", claimed, ws)
	}
	// Removing a ThisBuild setting (present in base, removed in head) must also widen.
	if ws, claimed := e.ClassifyChange("modules/api/build.sbt", tree.NewMapTree(globalHead), baseT, a); !claimed || len(ws) != 1 {
		t.Errorf("removing ThisBuild from subproject build.sbt must widen: claimed=%v ws=%+v", claimed, ws)
	}
}

func TestSbtHelperFactoryAndDynamicSlashFailClosedWithWholeRoot(t *testing.T) {
	cases := map[string]string{
		"helper_def_factory": `
def mk(n: String) = (project in file(n))
lazy val core = project
lazy val api = mk("api").dependsOn(core)
`,
		"dynamic_slash_segment": `
val sub = "api"
lazy val core = project
lazy val api = project in file("modules") / sub
`,
	}
	for name, buildSbt := range cases {
		t.Run(name, func(t *testing.T) {
			a := analyze(t, map[string]string{
				"build.sbt":                   buildSbt,
				"core/src/main/scala/C.scala": "package c\nclass C\n",
				"api/src/main/scala/A.scala":  "package a\nclass A\n",
			})
			if len(a.Unresolved) == 0 || a.Unresolved[0].Class != model.UnresolvedDynamic {
				t.Fatalf("expected UnresolvedDynamic for %s, got %+v", name, a.Unresolved)
			}
			hasWholeRoot := slices.ContainsFunc(a.Tests, func(u model.TestUnit) bool {
				return u.Project == "." && u.Whole
			})
			if !hasWholeRoot {
				t.Fatalf("expected Whole=true root sbt unit for %s, got %+v", name, a.Tests)
			}
		})
	}
}

func TestMillTypedModuleDepsTestDepsCustomTraitsAndFailClosed(t *testing.T) {
	a := analyze(t, map[string]string{
		"build.mill": `
import mill._, scalalib._

trait CommonModule extends ScalaModule {
  def moduleDeps: Seq[JavaModule] = Seq(shared)
}

object shared extends ScalaModule {}
object core extends ScalaModule {}
object testkit extends ScalaModule {}
object util extends ScalaModule {
  object test extends ScalaTests {}
}

object app extends CommonModule {
  override def moduleDeps: Seq[JavaModule] = super.moduleDeps ++ Seq(core)
  object test extends ScalaTests {
    def moduleDeps = super.moduleDeps ++ Seq(testkit, util.test)
  }
}
`,
		"shared/src/S.scala":   "package s\nclass S\n",
		"core/src/C.scala":     "package c\nclass C\n",
		"testkit/src/TK.scala": "package tk\nclass TK\n",
		"util/src/U.scala":     "package u\nclass U\n",
		"app/src/A.scala":      "package a\nclass A\n",
	})
	if len(a.Unresolved) != 0 {
		t.Fatalf("unexpected Unresolved on static Mill build: %+v", a.Unresolved)
	}
	for _, wantDep := range []string{"mill::shared", "mill::core", "mill::testkit", "mill::util"} {
		ok := slices.ContainsFunc(a.Edges, func(e model.Edge) bool {
			return e.From == Node("mill::app") && e.To == Node(wantDep) && e.Kind == model.EdgeProjectRef
		})
		if !ok {
			t.Errorf("missing Mill edge mill::app -> %s in %+v", wantDep, a.Edges)
		}
	}

	failClosedCases := map[string]string{
		"non_literal_moduleDeps_ident": `
import mill._, scalalib._
val commonDeps = Seq(core)
object core extends ScalaModule {}
object app extends ScalaModule { def moduleDeps = commonDeps }
`,
		"non_literal_super_plus_ident": `
import mill._, scalalib._
object core extends ScalaModule {}
object app extends ScalaModule { def moduleDeps = super.moduleDeps ++ extraDeps }
`,
		"scala3_braceless_object": `
import mill._, scalalib._
object core extends ScalaModule {}
object app extends ScalaModule:
  def moduleDeps = Seq(core)
`,
		"root_module": `
import mill._, scalalib._
object build extends RootModule with ScalaModule {}
`,
		"unrecognized_base_trait": `
import mill._, scalalib._
object core extends ScalaModule {}
object app extends CustomExternalPluginTrait {}
`,
	}
	for name, script := range failClosedCases {
		t.Run(name, func(t *testing.T) {
			oa := analyze(t, map[string]string{
				"build.mill":       script,
				"core/src/C.scala": "package c\nclass C\n",
				"app/src/A.scala":  "package a\nclass A\n",
			})
			if len(oa.Unresolved) == 0 || oa.Unresolved[0].Class != model.UnresolvedDynamic {
				t.Fatalf("expected UnresolvedDynamic for %s, got %+v", name, oa.Unresolved)
			}
			if len(oa.Tests) != 1 || oa.Tests[0].ID != "mill::" || !oa.Tests[0].Whole {
				t.Fatalf("expected Whole=true mill:: fallback for %s, got %+v", name, oa.Tests)
			}
		})
	}
}

type countingTree struct {
	tree.Tree
	filesCalls int
	readCalls  int
}

func (c *countingTree) Files() []string {
	c.filesCalls++
	return c.Tree.Files()
}

func (c *countingTree) Read(p string) ([]byte, error) {
	c.readCalls++
	return c.Tree.Read(p)
}

func TestClassifyChangeFastPathAndBuildFileParity(t *testing.T) {
	nonJVM := map[string]string{
		"packages/web/package.json":  `{"name":"web"}`,
		"packages/web/src/index.ts":  "export const v = 1\n",
		"services/api/go.mod":        "module example.com/api\n",
		"services/api/internal/a.go": "package internal\n",
		"cpp/t00/include/config.h":   "#pragma once\n",
	}
	baseCount := &countingTree{Tree: tree.NewMapTree(nonJVM)}
	headCount := &countingTree{Tree: tree.NewMapTree(nonJVM)}
	e := New(nil)

	for _, p := range []string{
		"packages/web/src/index.ts",
		"services/api/internal/a.go",
		"cpp/t00/include/config.h",
		"core/src/main/scala/Core.scala",
		"core/src/test/groovy/CoreSpec.groovy",
	} {
		ws, claimed := e.ClassifyChange(p, baseCount, headCount, nil)
		if claimed || len(ws) != 0 {
			t.Fatalf("ClassifyChange(%q) = (%+v, %v), want (nil, false)", p, ws, claimed)
		}
	}
	if baseCount.filesCalls != 0 || headCount.filesCalls != 0 || baseCount.readCalls != 0 || headCount.readCalls != 0 {
		t.Fatalf("expected 0 tree scans/reads on non-build paths, got base=(files:%d,reads:%d) head=(files:%d,reads:%d)",
			baseCount.filesCalls, baseCount.readCalls, headCount.filesCalls, headCount.readCalls)
	}
	if len(e.scache) != 0 || len(e.mlcache) != 0 {
		t.Fatalf("expected empty sbt/Mill model caches on non-build paths, got scache=%d mlcache=%d", len(e.scache), len(e.mlcache))
	}

	// Verify every sbt and Mill build/meta/launcher file pattern still classifies identically.
	sbtBase := tree.NewMapTree(map[string]string{
		"sbt-app/build.sbt":                "lazy val core = project\n",
		"sbt-app/core/build.sbt":           "name := \"core\"\n",
		"sbt-app/project/build.properties": "sbt.version=1.10.2\n",
		"sbt-app/project/plugins.sbt":      "addSbtPlugin(\"x\" % \"y\" % \"1.0\")\n",
		"sbt-app/project/Deps.scala":       "object Deps { val v = \"1.0\" }\n",
		"sbt-app/project/extra.txt":        "v1\n",
		"sbt-app/.sbtopts":                 "-J-Xmx2G\n",
		"sbt-app/.jvmopts":                 "-Xmx2G\n",
	})
	sbtHead := tree.NewMapTree(map[string]string{
		"sbt-app/build.sbt":                "lazy val core = project\nscalaVersion := \"3.3.3\"\n",
		"sbt-app/core/build.sbt":           "name := \"core-v2\"\n",
		"sbt-app/project/build.properties": "sbt.version=1.10.3\n",
		"sbt-app/project/plugins.sbt":      "addSbtPlugin(\"x\" % \"y\" % \"1.1\")\n",
		"sbt-app/project/Deps.scala":       "object Deps { val v = \"1.1\" }\n",
		"sbt-app/project/extra.txt":        "v2\n",
		"sbt-app/.sbtopts":                 "-J-Xmx4G\n",
		"sbt-app/.jvmopts":                 "-Xmx4G\n",
	})
	for _, p := range []string{
		"sbt-app/build.sbt",
		"sbt-app/project/build.properties",
		"sbt-app/project/plugins.sbt",
		"sbt-app/project/Deps.scala",
		"sbt-app/project/extra.txt",
		"sbt-app/.sbtopts",
		"sbt-app/.jvmopts",
	} {
		ws, claimed := e.ClassifyChange(p, sbtBase, sbtHead, nil)
		if !claimed || len(ws) != 1 {
			t.Errorf("sbt ClassifyChange(%q) = (%+v, %v), want 1 widening and claimed=true", p, ws, claimed)
		}
	}
	if ws, claimed := e.ClassifyChange("sbt-app/core/build.sbt", sbtBase, sbtHead, nil); !claimed || len(ws) != 0 {
		t.Errorf("sbt subproject local build.sbt = (%+v, %v), want (empty, true)", ws, claimed)
	}

	millBase := tree.NewMapTree(map[string]string{
		"mill-app/build.mill":           "import mill._, scalalib._\nobject core extends ScalaModule {}\n",
		"mill-app/sub/package.mill":     "package build.sub\n",
		"mill-app/sub/extra.mill.scala": "package build.sub\n",
		"mill-app/.mill-version":        "0.12.0\n",
		"mill-app/.config/mill-version": "0.12.0\n",
		"mill-app/.mill-jvm-opts":       "-Xmx2g\n",
		"mill-app/mill":                 "#!/bin/sh\n",
		"mill-app/millw":                "#!/bin/sh\n",
		"mill-app/mill.bat":             "@echo off\n",
	})
	millHead := tree.NewMapTree(map[string]string{
		"mill-app/build.mill":           "import mill._, scalalib._\nobject core extends ScalaModule { def scalaVersion = \"3.3.3\" }\n",
		"mill-app/sub/package.mill":     "package build.sub\nval x = 1\n",
		"mill-app/sub/extra.mill.scala": "package build.sub\nval y = 2\n",
		"mill-app/.mill-version":        "0.12.1\n",
		"mill-app/.config/mill-version": "0.12.1\n",
		"mill-app/.mill-jvm-opts":       "-Xmx4g\n",
		"mill-app/mill":                 "#!/bin/sh\n# updated\n",
		"mill-app/millw":                "#!/bin/sh\n# updated\n",
		"mill-app/mill.bat":             "@echo off\nrem updated\n",
	})
	for _, p := range []string{
		"mill-app/build.mill",
		"mill-app/sub/package.mill",
		"mill-app/sub/extra.mill.scala",
		"mill-app/.mill-version",
		"mill-app/.config/mill-version",
		"mill-app/.mill-jvm-opts",
		"mill-app/mill",
		"mill-app/millw",
		"mill-app/mill.bat",
	} {
		ws, claimed := e.ClassifyChange(p, millBase, millHead, nil)
		if !claimed || len(ws) != 1 {
			t.Errorf("Mill ClassifyChange(%q) = (%+v, %v), want 1 widening and claimed=true", p, ws, claimed)
		}
	}
}
