package scancache

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestGoScanRoundTrip(t *testing.T) {
	src := "package a_test\n\nimport (\n\t\"os\"\n\t_ \"embed\"\n)\n\n//go:embed a.txt all:static\n//go:embed \"open\nvar x string\n\nfunc TestX() { os.ReadFile(\"testdata/x.json\") }\n"
	tr := tree.NewMapTree(map[string]string{"a/a_test.go": src, "a/empty.go": "package a", "a/bad.go": "package", "a/c.go": "package a\nimport \"C\"\n"})
	c := New()
	for _, p := range []string{"a/a_test.go", "a/empty.go", "a/bad.go", "a/c.go"} {
		r, err := c.Scan(tr, p)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decode(encode(r))
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !reflect.DeepEqual(got, r) {
			t.Fatalf("%s: round trip mismatch\n got %+v\nwant %+v", p, got, r)
		}
	}
	r, _ := c.Scan(tr, "a/a_test.go")
	if r.Go == nil || len(r.Imports) != 2 || len(r.Go.Embeds) != 3 || len(r.Go.Strings) != 1 {
		t.Fatalf("unexpected scan: %+v %+v", r.Imports, r.Go)
	}
	b := encode(r)
	for i := len(b) - 1; i > len(b)-8; i-- {
		if _, err := decode(b[:i]); err == nil {
			t.Fatalf("truncated blob (%d of %d bytes) decoded", i, len(b))
		}
	}
	// Both trailers in one blob, and a repeated trailer, are handled deterministically.
	both := model.ScanResult{Rust: &model.RustScan{}, Go: &model.GoScan{Package: "p"}}
	if got, err := decode(encode(both)); err != nil || !reflect.DeepEqual(got, both) {
		t.Fatalf("rust+go trailer: %+v %v", got, err)
	}
	if _, err := decode(append(encode(r), encode(model.ScanResult{Go: &model.GoScan{}})[4:]...)); err == nil {
		t.Fatal("a repeated Go trailer must be rejected")
	}
}

func TestGoTestAndNonTestCacheKeysDoNotCollide(t *testing.T) {
	// Identical content (identical tree.Key / blob OID) in a.go vs a_test.go must not share a cache entry:
	// _test.go extracts fixture path strings whereas non-test .go drops non-relative strings.
	src := "package a\n\nimport \"os\"\n\nfunc helper() { _, _ = os.ReadFile(\"testdata/x.json\") }\n"
	tr := tree.NewMapTree(map[string]string{
		"a/a.go":      src,
		"a/a_test.go": src,
		"a/_test.go":  src,
		"b/b_test.go": src,
	})
	if tr.Key("a/a.go") != tr.Key("a/a_test.go") {
		t.Fatalf("MapTree keys unexpectedly differed: %q vs %q", tr.Key("a/a.go"), tr.Key("a/a_test.go"))
	}
	if cacheKey("go", "a/a.go", tr.Key("a/a.go")) == cacheKey("go", "a/a_test.go", tr.Key("a/a_test.go")) {
		t.Fatal("cacheKey collided between non-test .go and _test.go")
	}
	// A directory literally named foo_test.go containing a non-test .go file must stay non-test.
	if cacheKey("go", "foo_test.go/a.go", "k") != cacheKey("go", "a/a.go", "k") {
		t.Fatal("non-test file under *_test.go directory should use non-test cache key")
	}

	assertResult := func(t *testing.T, label string, nonTest, testRes model.ScanResult) {
		t.Helper()
		if nonTest.Go == nil || len(nonTest.Go.Strings) != 0 {
			t.Fatalf("%s: non-test .go unexpectedly retained strings: %+v", label, nonTest.Go)
		}
		if testRes.Go == nil || !slices.Contains(testRes.Go.Strings, "testdata/x.json") {
			t.Fatalf("%s: _test.go lost fixture strings (cache collision): %+v", label, testRes.Go)
		}
	}

	// 1. In-memory cache: scan non-test first, then _test.go (and _test.go basename).
	mem := New()
	rNon, err := mem.Scan(tr, "a/a.go")
	if err != nil {
		t.Fatal(err)
	}
	rTest, err := mem.Scan(tr, "a/a_test.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "mem non-test->test", rNon, rTest)
	if mem.Misses != 2 || mem.Hits != 0 {
		t.Fatalf("mem non-test->test: misses=%d hits=%d, want 2/0", mem.Misses, mem.Hits)
	}
	// Another _test.go with identical content hits the :test entry.
	rTest2, err := mem.Scan(tr, "b/b_test.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "mem test->test hit", rNon, rTest2)
	if mem.Hits != 1 {
		t.Fatalf("expected cache hit for second identical _test.go, hits=%d", mem.Hits)
	}
	// Reverse order: _test.go first, then non-test .go must not inherit test strings.
	memRev := New()
	rTestRev, err := memRev.Scan(tr, "a/_test.go")
	if err != nil {
		t.Fatal(err)
	}
	rNonRev, err := memRev.Scan(tr, "a/a.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "mem test->non-test", rNonRev, rTestRev)

	// 2. Persistent SQLite store: flush a.go, reopen, scan a_test.go, flush, reopen and verify both warm-hit cleanly.
	dir := t.TempDir()
	c1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c1.Scan(tr, "a/a.go"); err != nil || r.Go == nil || len(r.Go.Strings) != 0 {
		t.Fatalf("sqlite c1 a/a.go: %+v err=%v", r, err)
	}
	if err := c1.Close(); err != nil {
		t.Fatal(err)
	}

	c2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rTestSQL, err := c2.Scan(tr, "a/a_test.go")
	if err != nil {
		t.Fatal(err)
	}
	rNonSQL, err := c2.Scan(tr, "a/a.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "sqlite reopen", rNonSQL, rTestSQL)
	if err := c2.Close(); err != nil {
		t.Fatal(err)
	}

	c3, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	ct := &countTree{Tree: tr}
	rNonWarm, err := c3.Scan(ct, "a/a.go")
	if err != nil {
		t.Fatal(err)
	}
	rTestWarm, err := c3.Scan(ct, "a/a_test.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "sqlite warm", rNonWarm, rTestWarm)
	if ct.reads.Load() != 0 {
		t.Fatalf("sqlite warm run read %d files", ct.reads.Load())
	}

	// 3. Prefetch with both identical files concurrently (both memory and durable store).
	pf, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer pf.Close()
	if err := pf.Prefetch(context.Background(), tr, []string{"a/a.go", "a/a_test.go"}, 4); err != nil {
		t.Fatal(err)
	}
	ctPf := &countTree{Tree: tr}
	rNonPf, err := pf.Scan(ctPf, "a/a.go")
	if err != nil {
		t.Fatal(err)
	}
	rTestPf, err := pf.Scan(ctPf, "a/a_test.go")
	if err != nil {
		t.Fatal(err)
	}
	assertResult(t, "prefetch", rNonPf, rTestPf)
	if ctPf.reads.Load() != 0 {
		t.Fatalf("post-prefetch scan read %d files", ctPf.reads.Load())
	}
}
