package main

import (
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
