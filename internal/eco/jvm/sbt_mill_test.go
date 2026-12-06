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
