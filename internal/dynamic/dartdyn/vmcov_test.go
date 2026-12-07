package dartdyn

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseVMCoverage(t *testing.T) {
	raw := `{"type":"CodeCoverage","coverage":[
		{"source":"file:///repo/test/a_test.dart","hits":[4,1,5,2]},
		{"source":"package:my_pkg/math.dart","hits":[1,1,2,1,5,0,6,0]},
		{"source":"package:my_pkg/math.dart","hits":[5,3,6,0]}
	]}`
	got, err := ParseVMCoverage([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if FormatLineCov(got["file:///repo/test/a_test.dart"]) != "4-5|" {
		t.Fatalf("test cov = %q", FormatLineCov(got["file:///repo/test/a_test.dart"]))
	}
	if FormatLineCov(got["package:my_pkg/math.dart"]) != "1-2,5|6" {
		t.Fatalf("merged math cov = %q, want 1-2,5|6", FormatLineCov(got["package:my_pkg/math.dart"]))
	}

	for name, bad := range map[string]string{
		"bad json":       "{not json",
		"wrong type":     `{"type":"Other","coverage":[]}`,
		"odd hits":       `{"type":"CodeCoverage","coverage":[{"source":"a","hits":[1,2,3]}]}`,
		"negative line":  `{"type":"CodeCoverage","coverage":[{"source":"a","hits":[0,1]}]}`,
		"negative count": `{"type":"CodeCoverage","coverage":[{"source":"a","hits":[1,-1]}]}`,
	} {
		if _, err := ParseVMCoverage([]byte(bad), nil); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParseLCOV(t *testing.T) {
	raw := "SF:lib/math.dart\nDA:1,1\nDA:2,1\nDA:5,0\nDA:6,0\nend_of_record\n"
	baseDir := filepath.Join(t.TempDir(), "app")
	got, err := ParseLCOV([]byte(raw), baseDir)
	if err != nil {
		t.Fatal(err)
	}
	wantKey := filepath.Join(baseDir, "lib", "math.dart")
	if FormatLineCov(got[wantKey]) != "1-2|5-6" {
		t.Fatalf("got = %v, want %q", got, "1-2|5-6")
	}
	if _, err := ParseLCOV([]byte("DA:1,1\n"), baseDir); err == nil {
		t.Fatal("DA before SF must error")
	}
	if _, err := ParseLCOV([]byte("SF:lib/a.dart\nDA:bad,1\n"), baseDir); err == nil {
		t.Fatal("malformed DA must error")
	}
}

func TestParseReporterJSON(t *testing.T) {
	raw := strings.Join([]string{
		"Building package executable...",
		`{"type":"start"}`,
		`{"type":"suite","suite":{"id":0,"platform":"vm","path":"test/a_test.dart"}}`,
		`{"type":"testDone","testID":1,"result":"success","skipped":false,"hidden":true}`,
		`{"type":"testDone","testID":2,"result":"success","skipped":false,"hidden":false}`,
		`{"type":"testDone","testID":3,"result":"success","skipped":true,"hidden":false}`,
		`{"type":"done","success":true}`,
	}, "\n")
	sum := ParseReporterJSON([]byte(raw))
	if !sum.Done || !sum.Success || sum.Ran != 1 || sum.Passed != 1 || sum.Failed != 0 || len(sum.NonVMPlatforms) != 0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	browser := ParseReporterJSON([]byte(`{"type":"suite","suite":{"id":0,"platform":"chrome","path":"test/w_test.dart"}}` + "\n" + `{"type":"done","success":true}`))
	if !slices.Equal(browser.NonVMPlatforms, []string{"chrome"}) {
		t.Fatalf("expected chrome non-VM platform: %+v", browser)
	}
}

func TestLineCovRoundTrip(t *testing.T) {
	s := "1-3,7,10-12|4-6,8"
	ex, un, ok := ParseLineCov(s)
	if !ok {
		t.Fatal("ParseLineCov failed")
	}
	if !anyLineIn(ex, 2, 2) || anyLineIn(ex, 4, 6) || !anyLineIn(un, 5, 5) || !anyLineAtOrAfter(ex, 12) || anyLineAtOrAfter(ex, 13) {
		t.Fatalf("range helpers mismatch: ex=%v un=%v", ex, un)
	}
	for _, bad := range []string{"no-pipe", "0|1", "5-3|", "a|b"} {
		if _, _, ok := ParseLineCov(bad); ok {
			t.Errorf("ParseLineCov(%q) succeeded, want false", bad)
		}
	}
}

func TestLoadPackageConfigWorkspaceAndResolve(t *testing.T) {
	root := t.TempDir()
	wsTool := filepath.Join(root, ".dart_tool")
	pkgDir := filepath.Join(root, "packages", "core")
	if err := os.MkdirAll(wsTool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pkgDir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{
  "configVersion": 2,
  "packages": [
    {"name": "core", "rootUri": "../packages/core", "packageUri": "lib/", "languageVersion": "3.4"},
    {"name": "test", "rootUri": "file:///pub-cache/hosted/pub.dev/test-1.31.1", "packageUri": "lib/", "languageVersion": "3.4"}
  ]
}`
	if err := os.WriteFile(filepath.Join(wsTool, "package_config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	// Member package inherits workspace root .dart_tool/package_config.json.
	pc, err := LoadPackageConfig(root, "packages/core")
	if err != nil {
		t.Fatal(err)
	}
	abs, ok := pc.ResolvePackageURI("package:core/math.dart")
	if !ok {
		t.Fatal("failed to resolve package:core/math.dart")
	}
	if got := RepoRel(root, abs); got != "packages/core/lib/math.dart" {
		t.Fatalf("RepoRel = %q, want packages/core/lib/math.dart", got)
	}
	lines := pc.FingerprintLines(root)
	if !slices.Equal(lines, []string{"pkg:core=repo:packages/core@3.4", "pkg:test=ext:pub.dev/test-1.31.1@3.4"}) {
		t.Fatalf("FingerprintLines = %v", lines)
	}
}
