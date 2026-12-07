package rustdyn

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseCargoArtifacts(t *testing.T) {
	stream := strings.Join([]string{
		`{"reason":"compiler-message","message":{"message":"warning"}}`,
		`{"reason":"compiler-artifact","package_id":"path+file:///repo/crates/a#0.1.0","manifest_path":"/repo/crates/a/Cargo.toml","target":{"kind":["lib"],"name":"a","src_path":"/repo/crates/a/src/lib.rs"},"profile":{"test":false},"filenames":["/tmp/t/debug/deps/liba-123.rlib"],"executable":null}`,
		`{"reason":"compiler-artifact","package_id":"path+file:///repo/crates/b#0.1.0","manifest_path":"/repo/crates/b/Cargo.toml","target":{"kind":["test"],"name":"integ","src_path":"/repo/crates/b/tests/integ.rs"},"profile":{"test":true},"filenames":["/tmp/t/debug/deps/integ-456"],"executable":"/tmp/t/debug/deps/integ-456"}`,
		`{"reason":"build-finished","success":true}`,
	}, "\n")
	arts, err := ParseCargoArtifacts([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 2 || arts[0].ProfileTest || !arts[1].ProfileTest || arts[1].Executable != "/tmp/t/debug/deps/integ-456" {
		t.Fatalf("unexpected artifacts: %+v", arts)
	}
	if _, err := ParseCargoArtifacts([]byte(`{"reason":"build-finished","success":false}`)); err == nil {
		t.Error("build-finished success=false must error")
	}
	if _, err := ParseCargoArtifacts([]byte("{bad json")); err == nil {
		t.Error("malformed json must error")
	}
}

func TestParseDepInfo(t *testing.T) {
	dep := `/tmp/t/debug/deps/a-123.d: crates/a/src/lib.rs \
  crates/a/src/my\ file.rs crates/a/src/math.rs

/tmp/t/debug/deps/liba-123.rlib: crates/a/src/lib.rs
C:\repo\target\debug\deps\a.d: C:\repo\src\win.rs
crates/a/src/lib.rs:
`
	got := ParseDepInfo([]byte(dep))
	want := []string{
		`C:\repo\src\win.rs`,
		"crates/a/src/lib.rs",
		"crates/a/src/math.rs",
		"crates/a/src/my file.rs",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDepInfoCandidates(t *testing.T) {
	cands := depInfoCandidates(filepath.FromSlash("/tmp/t/debug/deps/libfoo-abc123.rlib"))
	want := []string{
		"/tmp/t/debug/deps/libfoo-abc123.rlib.d",
		"/tmp/t/debug/deps/libfoo-abc123.d",
		"/tmp/t/debug/deps/foo-abc123.d",
	}
	for _, w := range want {
		if !slices.Contains(cands, filepath.FromSlash(w)) {
			t.Errorf("missing %q in %v", w, cands)
		}
	}
}

func TestParseTestList(t *testing.T) {
	names, err := ParseTestList("tests::b: test\ntests::a: test\ntests::a: test\n")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"tests::a", "tests::b"}) {
		t.Fatalf("got %v", names)
	}
	if names, err := ParseTestList(""); err != nil || len(names) != 0 {
		t.Fatalf("empty list: %v %v", names, err)
	}
	for _, bad := range []string{
		"benches::fast: benchmark\n",
		"custom harness running...\n",
		"-flag_like: test\n",
		"has space: test\n",
	} {
		if _, err := ParseTestList(bad); err == nil {
			t.Errorf("%q must fail ParseTestList", bad)
		}
	}
}

func TestParseTestOutput(t *testing.T) {
	v := ParseTestOutput("running 1 test\ntest math::adds ... ok\ntest result: ok. 1 passed;\n", "math::adds")
	if !v.Ran || !v.Passed || v.Failed || v.Ignored || v.NoTests {
		t.Fatalf("ok verdict: %+v", v)
	}
	v = ParseTestOutput("running 1 test\ntest math::panics - should panic ... ok\n", "math::panics")
	if !v.Ran || !v.Passed {
		t.Fatalf("should_panic verdict: %+v", v)
	}
	v = ParseTestOutput("running 1 test\ntest math::slow ... ignored, slow test\n", "math::slow")
	if !v.Ran || !v.Ignored || v.Passed {
		t.Fatalf("ignored verdict: %+v", v)
	}
	v = ParseTestOutput("running 0 tests\ntest result: ok. 0 passed;\n", "math::missing")
	if v.Ran || !v.NoTests {
		t.Fatalf("zero verdict: %+v", v)
	}
}

func TestParseLLVMCovJSON(t *testing.T) {
	// Function 1 executed on lines 1-4 (closing col 2 -> includes line 4).
	// Function 2 unexecuted on lines 6-9 (closing at line 10 col 1 -> ends on line 9, NOT line 10).
	// Gap region on line 5 skipped.
	raw := `{
		"type": "llvm.coverage.json.export",
		"version": "2.0.1",
		"data": [{
			"files": [{
				"filename": "/repo/src/lib.rs",
				"segments": [
					[1, 30, 1, true, true, false],
					[4, 2, 0, false, false, false],
					[5, 1, 1, true, false, true],
					[6, 30, 0, 1, 1, 0],
					[10, 1, 0, false, false, false]
				]
			}]
		}]
	}`
	cov, err := ParseLLVMCovJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	ls := cov["/repo/src/lib.rs"]
	if ls == nil {
		t.Fatalf("missing file in %v", cov)
	}
	for l := 1; l <= 4; l++ {
		if !ls[l] {
			t.Errorf("line %d should be executed", l)
		}
	}
	if _, ok := ls[5]; ok {
		t.Error("gap line 5 should not be in LineSet")
	}
	for l := 6; l <= 9; l++ {
		if v, ok := ls[l]; !ok || v {
			t.Errorf("line %d should be instrumentable-unexecuted (got ok=%v v=%v)", l, ok, v)
		}
	}
	if _, ok := ls[10]; ok {
		t.Error("line 10 (col 1 terminator) should not be in LineSet")
	}
	got := ls.Format()
	if got != "1-4|6-9" {
		t.Fatalf("Format() = %q, want 1-4|6-9", got)
	}
	rt, ok := ParseLineTable(got)
	if !ok || rt.Format() != got {
		t.Fatalf("round-trip failed: %v %v", rt, ok)
	}

	for _, bad := range []string{
		`{bad`,
		`{"type":"other","data":[{}]}`,
		`{"type":"llvm.coverage.json.export","data":[]}`,
		`{"type":"llvm.coverage.json.export","data":[{"files":[{"filename":"a.rs","segments":[[1,2,3]]}]}]}`,
		`{"type":"llvm.coverage.json.export","data":[{"files":[{"filename":"a.rs","segments":[[10,1,1,true,true,false],[5,1,0,false,false,false]]}]}]}`,
	} {
		if _, err := ParseLLVMCovJSON([]byte(bad)); err == nil {
			t.Errorf("%q must error", bad)
		}
	}
}
