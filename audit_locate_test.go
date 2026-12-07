package bgraph

import (
	"context"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/audit"
	"github.com/qxbao/bgraph/internal/eco/cpp"
	"github.com/qxbao/bgraph/internal/eco/golang"
	"github.com/qxbao/bgraph/internal/eco/jvm"
	"github.com/qxbao/bgraph/internal/eco/swift"
	"github.com/qxbao/bgraph/internal/model"
)

// A loose heuristic in one ecosystem must neither claim another ecosystem's failure nor muddy a precise attribution.
func TestAuditResolvePrecedence(t *testing.T) {
	cppWhole := model.TestUnit{Eco: cpp.Name, ID: "cpp:cmake:.::all", Project: ".", Whole: true}
	ix := &virtualAuditIndex{root: "/repo", mappers: map[[2]string]*audit.Mapper{}, cppUnits: []model.TestUnit{cppWhole}}

	// A pytest xunit2 report written into the build tree is not a C/C++ failure.
	pytest := audit.Failure{Test: "tests.test_foo > test_bar", Classname: "tests.test_foo", Case: "test_bar", Suite: "pytest",
		Candidates: []string{"tests.test_foo", "pytest"}}
	if ms, amb := ix.resolve(pytest, audit.FormatJUnit, "/repo/build"); amb || len(ms) != 0 {
		t.Errorf("pytest failure claimed by the opaque C/C++ unit: %+v amb=%v", ms, amb)
	}
	// A CTest-shaped failure still falls back to the opaque unit.
	ctest := audit.Failure{Test: "smoke > smoke", Classname: "smoke", Case: "smoke", Suite: "Linux-c++", Candidates: []string{"smoke"}}
	if ms, _ := ix.resolve(ctest, audit.FormatJUnit, "/repo/build"); len(ms) != 1 || ms[0].unit.ID != cppWhole.ID {
		t.Errorf("CTest failure: %+v", ms)
	}

	// A JVM class attribution wins over the Swift opaque substring search.
	jvmUnit := model.TestUnit{Eco: jvm.Name, ID: "maven:app", Project: "app", Runner: jvm.RunnerMaven}
	swiftUnit := model.TestUnit{Eco: swift.Runner, ID: "swift:ios::all", Project: "ios", Whole: true}
	const jf, sf = "app/src/test/java/com/app/LoginTest.java", "ios/Tests/LoginTests.swift"
	ix = &virtualAuditIndex{
		root:          "/repo",
		mappers:       map[[2]string]*audit.Mapper{},
		jvmUnits:      []model.TestUnit{jvmUnit},
		jvmByDir:      map[string][]model.TestUnit{"app": {jvmUnit}},
		jvmFiles:      []string{jf},
		jvmStems:      map[string][]string{"LoginTest": {jf}},
		jvmProjects:   []string{"app"},
		swiftUnits:    []model.TestUnit{swiftUnit},
		swiftFiles:    []string{sf},
		swiftProjects: []string{"ios"},
		swiftSrc:      map[string]string{sf: "// mirrors app.LoginTest\nfunc testLogin() {}\n"},
	}
	surefire := audit.Failure{Test: "com.app.LoginTest > testLogin", Classname: "com.app.LoginTest", Case: "testLogin",
		Suite: "com.app.LoginTest", Candidates: []string{"com.app.LoginTest"}}
	ms, amb := ix.resolve(surefire, audit.FormatJUnit, "")
	if amb || len(ms) != 1 || ms[0].unit.ID != jvmUnit.ID || ms[0].file != jf {
		t.Errorf("Surefire failure should map to the JVM unit only: %+v amb=%v", ms, amb)
	}
}

func TestAuditDotnetStorageAssemblyName(t *testing.T) {
	root := initAuditTestRepo(t, map[string]string{
		"App.csproj":                       `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"App.cs":                           "namespace App; public class Main {}\n",
		"tests/Lib.Tests/Lib.Tests.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><AssemblyName>Lib.Specs</AssemblyName></PropertyGroup></Project>`,
		"tests/Lib.Tests/LibTests.cs":      "namespace Lib.Tests; public class LibTests {}\n",
		"tests/Own.Tests/Own.Tests.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><AssemblyName>$(Prefix).Own</AssemblyName></PropertyGroup></Project>`,
		"tests/Own.Tests/OwnTests.cs":      "namespace Own.Tests; public class OwnTests {}\n",
	})
	ctx := context.Background()
	ix, err := Open(ctx, root, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	an, err := ix.analyzeRev(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	// Only the root project is selected.
	sel := Selection{Scope: TierGraph, Changed: []string{"App.cs"}, Tests: []SelectedTest{
		{Unit: "dotnet:App.csproj", Project: ".", Runner: "dotnet"},
	}}
	trx := `<?xml version="1.0" encoding="utf-8"?>
<TestRun xmlns="http://microsoft.com/schemas/VisualStudio/TeamTest/2010">
  <TestDefinitions>
    <UnitTest id="1" storage="` + root + `/artifacts/bin/Lib.Tests/debug/Lib.Specs.dll"><TestMethod className="Generated.Specs" name="ByAssemblyName" /></UnitTest>
    <UnitTest id="2" storage="` + root + `/artifacts/bin/Unknown/debug/Unknown.dll"><TestMethod className="Generated.Other" name="SharedOutput" /></UnitTest>
    <UnitTest id="3" storage="` + root + `/tests/Own.Tests/bin/Debug/net8.0/Prefix.Own.dll"><TestMethod className="Generated.Own" name="OwnBin" /></UnitTest>
  </TestDefinitions>
  <Results>
    <UnitTestResult testId="1" testName="ByAssemblyName" outcome="Failed" />
    <UnitTestResult testId="2" testName="SharedOutput" outcome="Failed" />
    <UnitTestResult testId="3" testName="OwnBin" outcome="Failed" />
  </Results>
</TestRun>`
	rep := ix.auditSelection(sel, false, 3, an, []AuditResult{mustParseAudit(t, trx, "trx")})
	if len(rep.Missed) != 2 || len(rep.Unmapped) != 1 {
		t.Fatalf("missed=%+v unmapped=%+v", rep.Missed, rep.Unmapped)
	}
	// <AssemblyName> maps the shared-output assembly to its project, not to the root project nearest to artifacts/.
	if rep.Missed[0].Test != "Generated.Specs.ByAssemblyName" || rep.Missed[0].Unit != "dotnet:tests/Lib.Tests/Lib.Tests.csproj" {
		t.Errorf("missed[0] = %+v", rep.Missed[0])
	}
	// An assembly in a project's own bin/ folder is attributed to that project.
	if rep.Missed[1].Test != "Generated.Own.OwnBin" || rep.Missed[1].Unit != "dotnet:tests/Own.Tests/Own.Tests.csproj" {
		t.Errorf("missed[1] = %+v", rep.Missed[1])
	}
	// An unknown assembly in a shared output folder is unmapped rather than guessed to be the selected root project.
	if rep.Unmapped[0].Test != "Generated.Other.SharedOutput" {
		t.Errorf("unmapped = %+v", rep.Unmapped[0])
	}
}

func TestAuditGoJSONNotCoveredByOtherEcosystemWhole(t *testing.T) {
	root := initAuditTestRepo(t, map[string]string{
		"pom.xml":                         `<project><modelVersion>4.0.0</modelVersion><groupId>com.fx</groupId><artifactId>root</artifactId><version>1.0</version></project>`,
		"src/test/java/com/fx/RTest.java": "package com.fx; public class RTest {}\n",
		"go/go.mod":                       "module example.com/gofx\n\ngo 1.22\n",
		"go/pkg/x/x_test.go":              "package x\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n",
	})
	ctx := context.Background()
	ix, err := Open(ctx, root, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	an, err := ix.analyzeRev(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var rootJVM string
	for _, a := range an.Analyses {
		for _, u := range a.Tests {
			if u.Eco == jvm.Name && normDir(u.Project) == "." {
				rootJVM = u.ID
			}
			if u.Eco == golang.Name && u.Package != "example.com/gofx/pkg/x" {
				t.Fatalf("unexpected Go unit %+v", u)
			}
		}
	}
	if rootJVM == "" {
		t.Fatal("no root JVM unit")
	}
	// A Whole JVM unit at the repo root is selected; the Go package is not.
	sel := Selection{Scope: TierGraph, Changed: []string{"pom.xml"}, Tests: []SelectedTest{
		{Unit: rootJVM, Project: ".", Runner: "maven", Whole: true},
	}}
	goJSON := `{"Action":"run","Package":"example.com/gofx/pkg/x","Test":"TestX"}
{"Action":"fail","Package":"example.com/gofx/pkg/x","Test":"TestX"}
{"Action":"fail","Package":"example.com/gofx/pkg/x"}
`
	rep := ix.auditSelection(sel, false, 2, an, []AuditResult{mustParseAudit(t, goJSON, "auto")})
	if rep.Clean || len(rep.Missed) == 0 {
		t.Fatalf("Go failure must be missed, not covered by a JVM Whole unit: %+v", rep)
	}
}

func TestAuditAmbiguousWithinOneUnitReason(t *testing.T) {
	root := initAuditTestRepo(t, map[string]string{
		"php/composer.json":        `{"name":"fx/php"}`,
		"php/phpunit.xml":          `<phpunit><testsuites><testsuite name="all"><directory>tests</directory></testsuite></testsuites></phpunit>`,
		"php/tests/A/UserTest.php": "<?php\nnamespace A;\nclass UserTest {}\n",
		"php/tests/B/UserTest.php": "<?php\nnamespace B;\nclass UserTest {}\n",
	})
	ctx := context.Background()
	ix, err := Open(ctx, root, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	an, err := ix.analyzeRev(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	sel := Selection{Scope: TierGraph, Changed: []string{"php/src/X.php"}, Tests: []SelectedTest{
		{Unit: "php::php", Project: "php", Runner: "phpunit", ClassFilter: true, Classes: []string{"php/tests/A/UserTest.php"}},
	}}
	rep := ix.auditSelection(sel, false, 1, an, []AuditResult{
		mustParseAudit(t, `<testsuite><testcase classname="UserTest" name="testX"><failure/></testcase></testsuite>`, "junit"),
	})
	if len(rep.Unmapped) != 1 || rep.Unmapped[0].Unit != "php::php" ||
		!strings.Contains(rep.Unmapped[0].Reason, "between test files or classes of php::php") {
		t.Fatalf("unmapped = %+v (missed %+v)", rep.Unmapped, rep.Missed)
	}
}
