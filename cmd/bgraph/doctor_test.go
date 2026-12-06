package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph"
	"github.com/qxbao/bgraph/internal/rules"
)

func TestDoctorHealthyRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	write(t, root, "package.json", `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`)
	write(t, root, "src/a.ts", "export const a = 1\n")
	write(t, root, "src/a.test.ts", "import { a } from './a'\nconsole.log(a)\n")
	write(t, root, "go.mod", "module example.com/app\n\ngo 1.22\n")
	write(t, root, "pkg/x.go", "package pkg\n\nfunc X() int { return 1 }\n")
	write(t, root, "pkg/x_test.go", "package pkg\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { _ = X() }\n")
	write(t, root, "bgraph.toml", "[dynamic_layer]\necosystems = [\"go\"]\n\n[[rule]]\npaths = [\".editor/**\"]\naffects = \"none\"\nreason = \"editor metadata\"\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	code, out, errs := runCLI("doctor", "--root", root, "--json")
	if code != 0 {
		t.Fatalf("doctor --json: exit %d\nerr: %s\nout: %s", code, errs, out)
	}
	var rep bgraph.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if !rep.OK || len(rep.Issues) != 0 {
		t.Errorf("expected ok report, got ok=%v issues=%v warnings=%v", rep.OK, rep.Issues, rep.Warnings)
	}
	if rep.Git.Unborn || rep.Git.Head == "" || rep.Git.Shallow || rep.Git.DefaultBase != rep.Git.Head || rep.Git.DefaultBaseRef != "main" {
		t.Errorf("git = %+v", rep.Git)
	}
	if !rep.Config.Present || rep.Config.Source != "tracked" || !rep.Config.Valid || rep.Config.Rules != 1 || !slices.Equal(rep.Config.DynamicLayer, []string{"go"}) {
		t.Errorf("config = %+v", rep.Config)
	}
	if rep.Cache.StateDir != "" && (!rep.Cache.DBExists || rep.Cache.DBBytes <= 0) {
		t.Errorf("cache = %+v", rep.Cache)
	}
	if rep.Index == nil || rep.Index.TestUnits != 2 || rep.Index.Edges == 0 {
		t.Errorf("index = %+v", rep.Index)
	}
	var ecoNames []string
	for _, e := range rep.Ecosystems {
		ecoNames = append(ecoNames, e.Eco)
	}
	if !slices.Contains(ecoNames, "node") || !slices.Contains(ecoNames, "go") {
		t.Errorf("ecosystems = %+v", rep.Ecosystems)
	}
	var dynNames []string
	var goDyn *bgraph.DoctorDynamic
	for i := range rep.Dynamic {
		dynNames = append(dynNames, rep.Dynamic[i].Eco)
		if rep.Dynamic[i].Eco == "go" {
			goDyn = &rep.Dynamic[i]
		}
	}
	if !slices.Equal(dynNames, rules.DynamicEcosystems) {
		t.Errorf("dynamic ecosystems = %v, want %v", dynNames, rules.DynamicEcosystems)
	}
	if goDyn == nil || !goDyn.Enabled || goDyn.TestUnits != 1 {
		t.Errorf("go dynamic = %+v", goDyn)
	}

	// Text mode.
	code, textOut, errs := runCLI("doctor", "--root", root)
	if code != 0 {
		t.Fatalf("doctor text: exit %d\nerr: %s", code, errs)
	}
	for _, want := range []string{
		"status: ok",
		"default base:",
		"bgraph.toml: valid (tracked;",
		"dynamic_layer ecosystems: go",
		"node     projects=1  units=1 (vitest)",
		"go       projects=1  units=1 (go)",
		"jvm      enabled=off",
		"dotnet   enabled=off",
		"go       enabled=on",
	} {
		if !strings.Contains(textOut, want) {
			t.Errorf("doctor text missing %q:\n%s", want, textOut)
		}
	}
}

func TestDoctorBrokenConfigStillReportsIndex(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	write(t, root, "package.json", `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`)
	write(t, root, "src/a.test.ts", "console.log(1)\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	// Untracked local bgraph.toml with an unknown key.
	write(t, root, "bgraph.toml", "unknown_table_key = 123\n")

	code, out, errs := runCLI("doctor", "--root", root, "--json")
	if code != 0 {
		t.Fatalf("doctor --json on broken bgraph.toml: exit %d\nerr: %s", code, errs)
	}
	var rep bgraph.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if rep.OK {
		t.Errorf("expected rep.OK=false on invalid bgraph.toml")
	}
	if !rep.Config.Present || rep.Config.Source != "local" || rep.Config.Valid || rep.Config.Error == "" {
		t.Errorf("config = %+v", rep.Config)
	}
	if len(rep.Issues) == 0 || !strings.Contains(rep.Issues[0], "bgraph.toml") {
		t.Errorf("issues = %v", rep.Issues)
	}
	// Ecosystem analysis still ran with default rules despite the broken bgraph.toml.
	if rep.Index == nil || rep.Index.TestUnits != 1 {
		t.Errorf("index = %+v", rep.Index)
	}

	code, textOut, _ := runCLI("doctor", "--root", root)
	if code != 0 || !strings.Contains(textOut, "status: issues found") || !strings.Contains(textOut, "bgraph.toml: INVALID (local)") {
		t.Errorf("text output:\n%s", textOut)
	}
}

func TestDoctorStaleAndInvalidRuleDiagnostics(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "config", "core.autocrlf", "false")
	write(t, root, "package.json", `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`)
	write(t, root, "src/a.ts", "export const a = 1\n")
	write(t, root, "src/a.test.ts", "import { a } from './a'\nconsole.log(a)\n")
	write(t, root, "pyproject.toml", "[tool.pytest.ini_options]\n")
	write(t, root, "tests/test_ok.py", "def test_ok(): pass\n")
	write(t, root, "bgraph.toml", `
[[rule]]
paths = ["proto/**/*.proto"]
affects = ["services/does-not-exist"]
reason = "stale service path"

[[rule]]
paths = ["src/a.ts"]
affects = "none"
reason = "wrongly marks imported graph node harmless"

[[config]]
file = "missing.vitest.config.ts"
replaces = ["alias"]
reason = "removed config"

[[dynamic]]
file = "missing_plugin.py"
none = true
reason = "removed file"

[[generated]]
outputs = ["packages/gone/dist/**"]
owner = "packages/gone"
`)
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	code, out, errs := runCLI("doctor", "--root", root, "--json")
	if code != 0 {
		t.Fatalf("doctor: exit %d\n%s", code, errs)
	}
	var rep bgraph.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.OK {
		t.Errorf("expected rep.OK=false when [[rule]] target matches 0 test units")
	}
	joinedIssues := strings.Join(rep.Issues, "\n")
	if !strings.Contains(joinedIssues, `affects target "services/does-not-exist" matches no test unit`) {
		t.Errorf("missing unmatched-target issue in %v", rep.Issues)
	}
	joinedWarns := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{
		`rule_rejected`,
		`missing.vitest.config.ts`,
		`missing_plugin.py`,
		`packages/gone`,
	} {
		if !strings.Contains(joinedWarns, want) {
			t.Errorf("missing warning %q in:\n%s", want, joinedWarns)
		}
	}
}

func TestDoctorUnbornAndUsage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	unborn := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	git(t, unborn, "init", "-q", "-b", "main")

	code, out, errs := runCLI("doctor", "--root", unborn, "--json")
	if code != 0 {
		t.Fatalf("unborn doctor: exit %d\n%s", code, errs)
	}
	var rep bgraph.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !rep.Git.Unborn || rep.Index != nil {
		t.Errorf("unborn = %+v, index = %+v", rep.Git, rep.Index)
	}

	var o, e bytes.Buffer
	if run([]string{"doctor", "--help"}, &o, &e) != 0 {
		t.Error("doctor --help should exit 0")
	}
	if run([]string{"doctor", "extra"}, &o, &e) != 2 {
		t.Error("doctor extra arg should exit 2")
	}
	if run([]string{"doctor", "--root", t.TempDir()}, &o, &e) != 1 {
		t.Error("doctor outside git repo should exit 1")
	}
}
