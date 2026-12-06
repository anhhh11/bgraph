package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph"
)

func initSimpleRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	for rel, c := range files {
		write(t, root, rel, c)
	}
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")
	return root
}

func TestRunRecordFlagsAndErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runRecord([]string{"-h"}, &out, &errb); code != 0 {
		t.Fatalf("record -h: exit %d, stderr=%s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--bogus-flag"}, &out, &errb); code != 2 {
		t.Fatalf("record --bogus-flag: exit %d, want 2", code)
	}
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"extra-arg"}, &out, &errb); code != 2 {
		t.Fatalf("record extra-arg: exit %d, want 2", code)
	}
	// Non-git directory → exit 1.
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", t.TempDir()}, &out, &errb); code != 1 {
		t.Fatalf("record non-git: exit %d, want 1 (%s)", code, errb.String())
	}

	root := initSimpleRepo(t, map[string]string{
		"README.md": "# empty\n",
	})

	// Dirty working tree without --allow-dirty → exit 1.
	write(t, root, "README.md", "# dirty\n")
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", root}, &out, &errb); code != 1 {
		t.Fatalf("record dirty: exit %d, want 1 (%s)", code, errb.String())
	}

	// Unknown --eco → exit 1.
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", root, "--allow-dirty", "--eco", "bogus"}, &out, &errb); code != 1 {
		t.Fatalf("record bogus eco: exit %d, want 1 (%s)", code, errb.String())
	}

	// Repo with no test units → exit 1 ("no test unit to record").
	out.Reset()
	errb.Reset()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if code := runRecord([]string{"--root", root, "--allow-dirty", "--quiet", "--json"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no test unit") {
		t.Fatalf("record empty repo: exit %d, stderr=%s", code, errb.String())
	}

	// Real Go repo: record with --out (text + progress), import, then --resume --json (reused path).
	if _, err := exec.LookPath("go"); err != nil {
		return
	}
	goRoot := initSimpleRepo(t, map[string]string{
		"go.mod":      "module example.com/rec\n\ngo 1.22\n",
		"a/a.go":      "package a\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\nimport \"testing\"\nfunc TestA(t *testing.T) { if A() != 1 { t.Fatal() } }\n",
	})
	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	// Record into state dir (text output + progress callback).
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", goRoot, "--eco", "go", "--jobs", "1"}, &out, &errb); code != 0 {
		t.Fatalf("record go text: exit %d, stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "recorded:") || !strings.Contains(out.String(), "complete (and passed):") {
		t.Errorf("record text output: %s", out.String())
	}
	if !strings.Contains(errb.String(), "[1/1]") {
		t.Errorf("expected progress line on stderr, got: %s", errb.String())
	}

	// Second record with --resume --json: reuses stored record.
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", goRoot, "--eco", "go", "--jobs", "1", "--resume", "--quiet", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("record go resume json: exit %d, stderr=%s", code, errb.String())
	}
	var sum bgraph.RecordSummary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("record json parse: %v\n%s", err, out.String())
	}
	if sum.Reused != 1 {
		t.Errorf("expected Reused=1 on --resume, got %+v", sum)
	}

	// Record with --out to JSONL and verify text --resume reused line too.
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", goRoot, "--eco", "go", "--jobs", "1", "--resume", "--quiet"}, &out, &errb); code != 0 {
		t.Fatalf("record go resume text: exit %d, stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "reused (record still current, not run): 1") {
		t.Errorf("expected reused line in text output: %s", out.String())
	}

	outFile := filepath.Join(t.TempDir(), "records.jsonl")
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", goRoot, "--eco", "go", "--jobs", "1", "--quiet", "--out", outFile}, &out, &errb); code != 0 {
		t.Fatalf("record go --out: exit %d, stderr=%s", code, errb.String())
	}
	if info, err := os.Stat(outFile); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty records file %s, err=%v", outFile, err)
	}

	// Failing Go test covers the failure-tail progress reporting branch in runRecord.
	write(t, goRoot, "a/a_test.go", "package a\nimport \"testing\"\nfunc TestA(t *testing.T) { t.Fatal(\"boom\") }\n")
	out.Reset()
	errb.Reset()
	if code := runRecord([]string{"--root", goRoot, "--allow-dirty", "--eco", "go", "--jobs", "1"}, &out, &errb); code != 0 {
		t.Fatalf("record failing go test: exit %d, stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "failed: 1") || !strings.Contains(errb.String(), "failed") {
		t.Errorf("expected failed record output: out=%q err=%q", out.String(), errb.String())
	}
}

func TestCLIAffectedTextAndDynamicFlags(t *testing.T) {
	root := initSimpleRepo(t, map[string]string{
		"package.json":  `{"name":"txt","devDependencies":{"vitest":"^1.0.0"}}`,
		"src/a.ts":      "export const a = 1\n",
		"src/a.test.ts": "import { a } from './a'\nconsole.log(a)\n",
		"src/dyn.ts":    "export const load = (x: string) => import(x)\n",
	})
	// Add an unreferenced data file inside project (triggers module widening + Suggest + scopeDir) and edit src/a.ts.
	write(t, root, "src/a.ts", "export const a = 2\n")
	write(t, root, "src/extra.dat", "data\n")

	var out, errb bytes.Buffer
	if code := run([]string{"affected", "--root", root, "--base", "HEAD", "--dynamic=false"}, &out, &errb); code != 0 {
		t.Fatalf("affected text: exit %d, stderr=%s", code, errb.String())
	}
	got := out.String()
	for _, want := range []string{"scope: module", "widenings:", "selected tests:", "src/a.test.ts", "suggestion:"} {
		if !strings.Contains(got, want) {
			t.Errorf("affected text missing %q:\n%s", want, got)
		}
	}

	// --dynamic=true flag exercises dynamicFlag.Set("true").
	out.Reset()
	errb.Reset()
	if code := run([]string{"affected", "--root", root, "--base", "HEAD", "--dynamic=true", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("affected --dynamic=true: exit %d, stderr=%s", code, errb.String())
	}

	// Plain-text unresolved lists the dynamic import + suggestion block.
	out.Reset()
	errb.Reset()
	if code := run([]string{"unresolved", "--root", root, "--class", "dynamic"}, &out, &errb); code != 0 {
		t.Fatalf("unresolved dynamic: exit %d, stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "src/dyn.ts") || !strings.Contains(out.String(), "bgraph.toml suggestion:") {
		t.Errorf("unresolved output:\n%s", out.String())
	}
}

func TestRunDynamicImportAndStatus(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runDynamic(nil, &out, &errb); code != 2 {
		t.Fatalf("dynamic no args: exit %d", code)
	}
	if code := runDynamic([]string{"status", "-h"}, &out, &errb); code != 0 {
		t.Fatalf("dynamic status -h: exit %d", code)
	}
	if code := runDynamic([]string{"import", "-h"}, &out, &errb); code != 0 {
		t.Fatalf("dynamic import -h: exit %d", code)
	}
	if code := runDynamic([]string{"status", "--bogus"}, &out, &errb); code != 2 {
		t.Fatalf("dynamic status --bogus: exit %d", code)
	}
	if code := runDynamic([]string{"status", "--root", t.TempDir()}, &out, &errb); code != 1 {
		t.Fatalf("dynamic status non-git: exit %d", code)
	}

	root := initSimpleRepo(t, map[string]string{
		"go.mod":      "module example.com/d\n\ngo 1.22\n",
		"a/a.go":      "package a\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\nimport \"testing\"\nfunc TestA(t *testing.T) { _ = A() }\n",
	})
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	// Import missing file → exit 1.
	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"import", "--root", root, filepath.Join(t.TempDir(), "missing.jsonl")}, &out, &errb); code != 1 {
		t.Fatalf("import missing: exit %d, want 1", code)
	}

	// Import empty JSONL file → 0 records imported, exit 0.
	recFile := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(recFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"import", "--root", root, recFile}, &out, &errb); code != 0 || !strings.Contains(out.String(), "imported 0 records") {
		t.Fatalf("import empty: exit %d out=%q err=%q", code, out.String(), errb.String())
	}

	// Status across default ecosystems in JSON (array) and text.
	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"status", "--root", root, "--json"}, &out, &errb); code != 0 {
		t.Fatalf("status --json: exit %d err=%s", code, errb.String())
	}
	var sts []bgraph.DynamicStatus
	if err := json.Unmarshal(out.Bytes(), &sts); err != nil {
		t.Fatalf("status json array: %v\n%s", err, out.String())
	}
	if len(sts) == 0 || sts[0].Eco != "go" {
		t.Fatalf("expected go status entry, got %+v", sts)
	}

	// Status with --eco go in JSON (object) and text.
	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"status", "--root", root, "--eco", "go", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("status --eco go --json: exit %d err=%s", code, errb.String())
	}
	var single bgraph.DynamicStatus
	if err := json.Unmarshal(out.Bytes(), &single); err != nil || single.Eco != "go" {
		t.Fatalf("status single json: %v %+v", err, single)
	}

	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"status", "--root", root, "--eco", "go"}, &out, &errb); code != 0 {
		t.Fatalf("status text: exit %d err=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "go:") || !strings.Contains(out.String(), "usable at HEAD:") {
		t.Errorf("status text output: %s", out.String())
	}

	// Status with unknown --eco → exit 1.
	out.Reset()
	errb.Reset()
	if code := runDynamic([]string{"status", "--root", root, "--eco", "nope"}, &out, &errb); code != 1 {
		t.Fatalf("status unknown eco: exit %d, want 1", code)
	}
}

func TestPrintStatusDetails(t *testing.T) {
	var out bytes.Buffer
	printStatus(&out, bgraph.DynamicStatus{
		Eco:        "python",
		Store:      "/tmp/records.sqlite",
		Records:    5,
		Units:      3,
		TestUnits:  4,
		CurrentEnv: 2,
		Usable:     1,
		EnvError:   "python not found",
		Unusable:   map[string]int{"stale": 1, "incomplete": 2},
		Reasons:    map[string]int{"subprocess": 2},
	})
	got := out.String()
	for _, want := range []string{"python: /tmp/records.sqlite", "environment: python not found", "not usable at HEAD:", "stale", "incomplete reasons:", "subprocess"} {
		if !strings.Contains(got, want) {
			t.Errorf("printStatus missing %q:\n%s", want, got)
		}
	}
}

// TestDynamicStatusIncludesJVMAndDotnet verifies that `bgraph dynamic status` (without --eco) includes jvm and dotnet
// when they have test units, records, or are enabled in bgraph.toml, and prints `enabled:` in text output.
func TestDynamicStatusIncludesJVMAndDotnet(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	write(t, root, "pom.xml", `<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></project>`)
	write(t, root, "src/test/java/p/ATest.java", "package p;\npublic class ATest {}\n")
	write(t, root, "tests/App.Tests/App.Tests.csproj", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	write(t, root, "tests/App.Tests/UnitTest1.cs", "namespace App.Tests; public class UnitTest1 {}\n")
	write(t, root, "bgraph.toml", "[dynamic_layer]\necosystems = [\"jvm\"]\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	code, out, errs := runCLI("dynamic", "status", "--root", root, "--json")
	if code != 0 {
		t.Fatalf("dynamic status --json: exit %d\nerr: %s\nout: %s", code, errs, out)
	}
	var sts []bgraph.DynamicStatus
	if err := json.Unmarshal([]byte(out), &sts); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	var ecos []string
	var jvmEnabled bool
	for _, st := range sts {
		ecos = append(ecos, st.Eco)
		if st.Eco == "jvm" {
			jvmEnabled = st.Enabled
		}
	}
	if !slices.Contains(ecos, "jvm") || !slices.Contains(ecos, "dotnet") {
		t.Fatalf("default dynamic status omitted jvm or dotnet: got %v", ecos)
	}
	if !jvmEnabled {
		t.Errorf("expected jvm Enabled=true from bgraph.toml")
	}

	code, textOut, errs := runCLI("dynamic", "status", "--root", root)
	if code != 0 {
		t.Fatalf("dynamic status text: exit %d\nerr: %s", code, errs)
	}
	for _, want := range []string{"jvm:", "enabled: yes", "dotnet:", "enabled: no"} {
		if !strings.Contains(textOut, want) {
			t.Errorf("dynamic status text missing %q:\n%s", want, textOut)
		}
	}
}

func TestDynamicImportAndStatusSingleEco(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	write(t, root, "go.mod", "module example.com/fx\n\ngo 1.22\n")
	write(t, root, "a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	rec := bgraph.DynamicRecord{
		Eco:       "go",
		Unit:      "go:a#TestA",
		Collector: "go-cover-2",
		Env:       "env-1",
		Recorded:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Pass:      true,
		Complete:  true,
		Deps:      map[string]string{},
	}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	jsonl := filepath.Join(t.TempDir(), "records.jsonl")
	if err := os.WriteFile(jsonl, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errs := runCLI("dynamic", "import", "--root", root, jsonl)
	if code != 0 || !strings.Contains(out, "imported 1 records") {
		t.Fatalf("import: exit %d, out=%q, err=%q", code, out, errs)
	}

	code, out, errs = runCLI("dynamic", "status", "--root", root, "--eco", "go", "--json")
	if code != 0 {
		t.Fatalf("status --eco go: exit %d\n%s", code, errs)
	}
	var st bgraph.DynamicStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if st.Eco != "go" || st.Records != 1 || st.Units != 1 {
		t.Errorf("status = %+v", st)
	}
}

func TestRecordUsageIncludesResumeAndDoctor(t *testing.T) {
	code, out, _ := runCLI("help")
	if code != 0 {
		t.Fatalf("help exit %d", code)
	}
	if !strings.Contains(out, "[--resume]") {
		t.Errorf("usage missing [--resume]:\n%s", out)
	}
	if strings.Contains(out, "not implemented") || !strings.Contains(out, "bgraph doctor") || !strings.Contains(out, "bgraph dependents") {
		t.Errorf("usage not updated for doctor/dependents:\n%s", out)
	}
}
