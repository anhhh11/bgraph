package jvm

import (
	"path"
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func hasEdge(a []model.Edge, from, to string, kind model.EdgeKind) bool {
	return slices.ContainsFunc(a, func(e model.Edge) bool { return e.From == from && e.To == to && e.Kind == kind })
}

// An sbt build with no root build.sbt (only project/) runs from the build root, never from the project/ meta-build.
func TestSbtBuildWithoutRootBuildSbtRunsFromRoot(t *testing.T) {
	a := analyze(t, map[string]string{
		"backend/project/build.properties":         "sbt.version=1.10.2\n",
		"backend/src/main/scala/A.scala":           "package a\nobject A\n",
		"backend/src/test/scala/ASpec.scala":       "package a\nclass ASpec\n",
		"backend/project/Dependencies.scala":       "object Dependencies\n",
		"backend/project/target/ignored.scala":     "object X\n",
		"backend/project/project/build.properties": "",
	})
	if len(a.Tests) == 0 {
		t.Fatal("no sbt unit")
	}
	for _, u := range a.Tests {
		if u.Runner != RunnerSbt {
			continue
		}
		bf, _ := ParseLaunchConfig(u.Config)
		if path.Dir(bf) != "backend" {
			t.Errorf("%s: launch build file %q, want a file of backend/ (not backend/project/)", u.ID, bf)
		}
	}
}

// Mill: only modules with test objects are test units, with the names of their test objects; a module without one stays in
// the graph (its files are owned and dependents reach it).
func TestMillTestObjectsDecideTestUnits(t *testing.T) {
	a := analyze(t, map[string]string{
		"build.mill": `
import mill._, scalalib._

object core extends ScalaModule {}

object app extends ScalaModule {
  def moduleDeps = Seq(core)
  object test extends ScalaTests
  object it extends ScalaTests
}
`,
		"core/src/Core.scala":               "package core\ncase class Core(v: Int)\n",
		"core/src/testkit/Assertions.scala": "package testkit\nobject Assertions\n",
		"app/src/App.scala":                 "package app\nimport core.Core\nclass App(c: Core)\n",
		"app/test/src/AppSpec.scala":        "package app\nclass AppSpec\n",
		"app/it/src/AppIt.scala":            "package app\nclass AppIt\n",
	})
	var ids []string
	for _, u := range a.Tests {
		ids = append(ids, u.ID)
		if u.ID == "mill::app" && !slices.Equal(u.TestModules, []string{"test", "it"}) {
			t.Errorf("mill::app test modules = %v, want [test it]", u.TestModules)
		}
	}
	if !slices.Equal(ids, []string{"mill::app"}) {
		t.Fatalf("mill test units = %v, want only mill::app (core has no test object)", ids)
	}
	if !hasEdge(a.Edges, Node("mill::core"), "core/src/Core.scala", model.EdgeImplicit) {
		t.Error("core's sources are no longer owned by its (test-less) unit")
	}
	if !hasEdge(a.Edges, Node("mill::app"), Node("mill::core"), model.EdgeProjectRef) {
		t.Error("missing moduleDeps edge mill::app -> mill::core")
	}
	for p, want := range map[string]model.Role{
		"core/src/testkit/Assertions.scala": model.RoleSource, // a package named testkit is not a test source set in Mill
		"app/test/src/AppSpec.scala":        model.RoleTest,
		"app/it/src/AppIt.scala":            model.RoleTest,
	} {
		if a.Roles[p] != want {
			t.Errorf("role of %s = %q, want %q", p, a.Roles[p], want)
		}
	}
}

// A foreign manifest inside a module's source tree is part of the module; one next to the modules is not.
func TestSbtForeignManifestInsideModuleSrcIsOwned(t *testing.T) {
	a := analyze(t, map[string]string{
		"project/build.properties":                    "sbt.version=1.10.2\n",
		"build.sbt":                                   "lazy val core = (project in file(\"core\"))\n",
		"core/src/main/scala/Core.scala":              "package core\nobject Core\n",
		"core/src/test/scala/CoreSpec.scala":          "package core\nclass CoreSpec\n",
		"core/src/main/resources/webapp/package.json": `{"name":"webapp"}`,
		"core/src/main/resources/webapp/index.html":   "<html></html>\n",
		"frontend/package.json":                       `{"name":"frontend"}`,
		"frontend/index.html":                         "<html></html>\n",
	})
	if !hasEdge(a.Edges, Node("sbt::core"), "core/src/main/resources/webapp/index.html", model.EdgeImplicit) {
		t.Error("a resource directory with a package.json inside core/src is not owned by sbt::core")
	}
	for _, e := range a.Edges {
		if e.To == "frontend/index.html" && e.Kind == model.EdgeImplicit {
			t.Errorf("the foreign frontend/ subtree is claimed: %+v", e)
		}
	}
}

// Path literals of Groovy/Scala testFixtures sources are dependencies of the module, as for Java/Kotlin.
func TestGroovyTestFixturesLiteralsAreWired(t *testing.T) {
	a := analyze(t, map[string]string{
		"settings.gradle":                             "include('app')\n",
		"app/build.gradle":                            "plugins { id 'java-test-fixtures' }\n",
		"app/src/main/java/App.java":                  "class App {}\n",
		"app/src/testFixtures/groovy/Fixtures.groovy": "class Fixtures { def f = new File('../shared/data/seed.json') }\n",
		"shared/data/seed.json":                       "{}\n",
	})
	found := false
	for _, e := range a.Edges {
		if e.To == "shared/data/seed.json" && e.Kind == model.EdgeInclude {
			found = true
		}
	}
	if !found {
		t.Fatalf("no include edge to shared/data/seed.json from the testFixtures literal: %+v", a.Edges)
	}
}

// test/ and it/ at a Maven or Gradle module root are not test source sets (that layout is Mill's).
func TestTopLevelTestDirIsNotTestOutsideMill(t *testing.T) {
	a := analyze(t, map[string]string{
		"pom.xml":              `<project><artifactId>root</artifactId></project>`,
		"src/main/java/A.java": "class A {}\n",
		"test/Helper.java":     "class Helper {}\n",
		"it/Support.java":      "class Support {}\n",
	})
	for _, p := range []string{"test/Helper.java", "it/Support.java"} {
		if a.Roles[p] != model.RoleSource {
			t.Errorf("role of %s = %q, want source", p, a.Roles[p])
		}
	}
}

// Same-package wiring goes through one node per (package, owners) group: a test file still reaches every main file of its
// package, with a number of edges linear in the package size.
func TestSamePackageWiringIsLinear(t *testing.T) {
	files := map[string]string{
		"project/build.properties":          "sbt.version=1.10.2\n",
		"build.sbt":                         "lazy val core = (project in file(\"core\"))\n",
		"core/src/test/scala/p/PSpec.scala": "package p\nclass PSpec\n",
	}
	const n = 40
	var mains []string
	for i := 0; i < n; i++ {
		f := "core/src/main/scala/p/F" + string(rune('A'+i%26)) + string(rune('a'+i/26)) + ".scala"
		files[f] = "package p\nclass X\n"
		mains = append(mains, f)
	}
	a := analyze(t, files)
	adj := map[string][]string{}
	pkgEdges := 0
	for _, e := range a.Edges {
		if e.Kind == model.EdgeImport {
			adj[e.From] = append(adj[e.From], e.To)
			pkgEdges++
		}
	}
	reach := map[string]bool{}
	q := []string{"core/src/test/scala/p/PSpec.scala"}
	for len(q) > 0 {
		c := q[0]
		q = q[1:]
		for _, nx := range adj[c] {
			if !reach[nx] {
				reach[nx] = true
				q = append(q, nx)
			}
		}
	}
	for _, m := range mains {
		if !reach[m] {
			t.Fatalf("the test file does not reach %s through same-package edges", m)
		}
	}
	// n+1 files each with one edge to the group node, plus n edges from the node: about 2n, not n².
	if pkgEdges > 3*(n+1) {
		t.Errorf("%d same-package edges for %d files: not linear", pkgEdges, n+1)
	}
}
