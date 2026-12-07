package dartdyn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/tree"
)

func setupRecordFixture(t *testing.T, files map[string]string) (string, *PackageConfig, tree.Tree) {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tool := filepath.Join(root, ".dart_tool")
	if err := os.MkdirAll(tool, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"configVersion":2,"packages":[{"name":"app","rootUri":"../","packageUri":"lib/","languageVersion":"3.4"}]}`
	if err := os.WriteFile(filepath.Join(tool, "package_config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	pc, err := LoadPackageConfig(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	return root, pc, tree.NewMapTree(files)
}

func TestRecordOfCompleteAndFaultInjection(t *testing.T) {
	baseFiles := map[string]string{
		"lib/math.dart":      "int add(int a, int b) {\n  return a + b;\n}\nint mul(int a, int b) {\n  return a * b;\n}\n",
		"test/add_test.dart": "import 'package:app/math.dart';\nvoid main() {\n  add(1, 2);\n}\n",
		"test/helpers.dart":  "int helper() {\n  return 42;\n}\n",
	}
	root, pc, wt := setupRecordFixture(t, baseFiles)
	now := time.Unix(1000, 0).UTC()
	goodReporter := ReporterSummary{
		Events: 4, Done: true, Success: true, Ran: 1, Passed: 1,
		Suites: []SuiteInfo{{ID: 0, Platform: "vm", Path: "test/add_test.dart"}},
	}
	testAbs := filepath.Join(root, "test", "add_test.dart")
	u := Unit{ID: "test/add_test.dart", Project: ".", Runner: RunnerDart, PkgConfig: pc}

	t.Run("complete VM JSON record", func(t *testing.T) {
		o := Outcome{
			Unit: u.ID, CoverageFormat: "vm-json", Reporter: goodReporter,
			Coverage: map[string]map[int]int{
				fileURI(testAbs):        {2: 1, 3: 1},
				"package:app/math.dart": {1: 1, 2: 1, 4: 0, 5: 0},
			},
		}
		r := RecordOf(o, u, wt, root, "env1", "deadbeef", now)
		if !r.Pass || !r.Complete || r.Incomplete != "" {
			t.Fatalf("want complete passing record, got %+v", r)
		}
		if r.LineCov["lib/math.dart"] != "1-2|4-5" || r.LineCov["test/add_test.dart"] != "2-3|" {
			t.Fatalf("LineCov = %+v", r.LineCov)
		}
		if r.Deps["lib/math.dart"] != wt.Key("lib/math.dart") || r.Deps["test/add_test.dart"] != wt.Key("test/add_test.dart") {
			t.Fatalf("Deps = %+v", r.Deps)
		}
	})

	t.Run("complete Flutter LCOV record keeps test helpers fail-closed without LineCov", func(t *testing.T) {
		fu := Unit{ID: "test/add_test.dart", Project: ".", Runner: RunnerFlutter, PkgConfig: pc, StaticDeps: []string{"lib/math.dart", "test/helpers.dart"}}
		o := Outcome{
			Unit: fu.ID, CoverageFormat: "lcov", Reporter: goodReporter,
			Coverage: map[string]map[int]int{
				filepath.Join(root, "lib", "math.dart"): {1: 1, 2: 1, 4: 0, 5: 0},
			},
		}
		r := RecordOf(o, fu, wt, root, "env1", "deadbeef", now)
		if !r.Pass || !r.Complete {
			t.Fatalf("want complete Flutter record, got %+v", r)
		}
		if r.Deps["test/helpers.dart"] == "" {
			t.Fatalf("expected test/helpers.dart in Deps: %+v", r.Deps)
		}
		if _, hasLC := r.LineCov["test/helpers.dart"]; hasLC {
			t.Fatalf("test/helpers.dart omitted by LCOV must NOT have LineCov: %+v", r.LineCov)
		}
	})

	// Fault-injection cases for every incomplete reason.
	incompleteSourceCases := []struct {
		name, src, want string
	}{
		{"dart:io import", "import 'dart:io';\nvoid main() {}\n", "dart:io"},
		{"escaped dart:io import", "import 'dart:%69o';\nvoid main() {}\n", "escaped import URI"},
		{"Process.run call", "void main() { Process.run('ls', []); }\n", "dart:io"},
		{"package:file import", "import 'package:file/local.dart';\nvoid main() {}\n", "dart:io"},
		{"dart:ffi import", "import 'dart:ffi';\nvoid main() {}\n", "dart:ffi"},
		{"package:ffi import", "import 'package:ffi/ffi.dart';\nvoid main() {}\n", "dart:ffi"},
		{"dart:isolate import", "import 'dart:isolate';\nvoid main() {}\n", "isolate"},
		{"spawnHybridCode", "void main() { spawnHybridCode('main() {}'); }\n", "isolate"},
		{"dart:mirrors import", "import 'dart:mirrors';\nvoid main() {}\n", "dart:mirrors"},
		{"Flutter rootBundle", "void main() { rootBundle.loadString('a.txt'); }\n", "Flutter assets"},
		{"Flutter matchesGoldenFile", "void main() { matchesGoldenFile('g.png'); }\n", "Flutter assets"},
		{"uncertain scan", "void main() { final s = 'unterminated;\n}\n", "uncertain scan"},
		{"package:analyzer import", "import 'package:analyzer/dart/analysis/utilities.dart';\nvoid main() {}\n", "reads sources or goldens through package:analyzer"},
		{"package:build_test import", "import 'package:build_test/build_test.dart';\nvoid main() {}\n", "package:build_test"},
		{"package:source_gen_test import", "import 'package:source_gen_test/source_gen_test.dart';\nvoid main() {}\n", "package:source_gen_test"},
		{"package:build import", "import 'package:build/build.dart';\nvoid main() {}\n", "package:build "},
		{"package:golden_toolkit import", "import 'package:golden_toolkit/golden_toolkit.dart';\nvoid main() {}\n", "package:golden_toolkit"},
		{"coverage:ignore marker", "void main() {\n  print(1); // coverage:ignore-line\n}\n", "coverage:ignore markers"},
	}
	for _, tc := range incompleteSourceCases {
		t.Run("incomplete source/"+tc.name, func(t *testing.T) {
			files := map[string]string{
				"lib/math.dart":      baseFiles["lib/math.dart"],
				"test/add_test.dart": tc.src,
			}
			rRoot, rPC, rWT := setupRecordFixture(t, files)
			ru := Unit{ID: "test/add_test.dart", Project: ".", Runner: RunnerDart, PkgConfig: rPC}
			o := Outcome{
				Unit: ru.ID, CoverageFormat: "vm-json", Reporter: goodReporter,
				Coverage: map[string]map[int]int{
					fileURI(filepath.Join(rRoot, "test", "add_test.dart")): {1: 1},
				},
			}
			r := RecordOf(o, ru, rWT, rRoot, "env1", "deadbeef", now)
			if r.Complete || !strings.Contains(r.Incomplete, tc.want) {
				t.Fatalf("got Complete=%v Incomplete=%q, want substring %q", r.Complete, r.Incomplete, tc.want)
			}
		})
	}

	t.Run("incomplete runtime/coverage faults", func(t *testing.T) {
		faults := []struct {
			name string
			o    Outcome
			want string
		}{
			{"timed out", Outcome{Unit: u.ID, TimedOut: true, CoverageFormat: "vm-json"}, "timed out"},
			{"runner error", Outcome{Unit: u.ID, Err: "spawn failed", CoverageFormat: "vm-json"}, "spawn failed"},
			{"missing canary", Outcome{Unit: u.ID, CoverageFormat: "vm-json", Reporter: goodReporter, Coverage: map[string]map[int]int{"package:app/math.dart": {1: 1}}}, "missing coverage canary"},
			{"non-VM platform", Outcome{Unit: u.ID, CoverageFormat: "vm-json", Reporter: ReporterSummary{Events: 2, Done: true, Success: true, Ran: 1, NonVMPlatforms: []string{"chrome"}}}, "non-VM test platform"},
			{"zero tests ran", Outcome{Unit: u.ID, CoverageFormat: "vm-json", Reporter: ReporterSummary{Events: 2, Done: true, Success: true, Ran: 0}}, "zero tests ran"},
			{"untracked repo file", Outcome{Unit: u.ID, CoverageFormat: "vm-json", Reporter: goodReporter, Coverage: map[string]map[int]int{
				fileURI(testAbs): {2: 1},
				fileURI(filepath.Join(root, "lib/gen.dart")): {1: 1},
			}}, "untracked repository file"},
		}
		for _, f := range faults {
			r := RecordOf(f.o, u, wt, root, "env1", "deadbeef", now)
			if r.Complete || !strings.Contains(r.Incomplete, f.want) {
				t.Errorf("%s: got Complete=%v Incomplete=%q, want %q", f.name, r.Complete, r.Incomplete, f.want)
			}
		}
	})
}

// fileURI is the file: URI the Dart VM reports for the absolute path abs (file:///C:/x on Windows, file:///x elsewhere).
func fileURI(abs string) string {
	return "file:///" + strings.TrimPrefix(filepath.ToSlash(abs), "/")
}

// A package whose name only starts like a source-reading one is not flagged.
func TestAuditDartSourcePackagePrefixes(t *testing.T) {
	for _, src := range []string{
		"import 'package:build_config/build_config.dart';\n",
		"import 'package:analyzer_x/a.dart';\n",
		"import 'package:app/build.dart';\n",
	} {
		if r := auditDartSource("test/a_test.dart", []byte(src)); len(r) != 0 {
			t.Errorf("%q: unexpected reasons %v", src, r)
		}
	}
}
