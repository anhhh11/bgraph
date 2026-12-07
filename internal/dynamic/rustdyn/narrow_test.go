package rustdyn

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func memTree(files map[string]string) tree.Tree {
	return tree.NewMapTree(files)
}

func TestGuardFaultInjection(t *testing.T) {
	baseSel := model.Selection{Scope: model.TierGraph, Changed: []string{"src/lib.rs"}}
	okChange := dynamic.Change{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644",
		BaseRole: model.RoleSource, HeadRole: model.RoleSource}

	if ch, why := Guard(baseSel, []dynamic.Change{okChange}); why != "" || len(ch) != 1 || ch[0].Kind != KindLines {
		t.Fatalf("valid source edit rejected: %+v %q", ch, why)
	}

	// Integration test file -> KindTest; unreferenced doc -> KindDoc.
	testCh := dynamic.Change{Path: "tests/api.rs", Status: 'M', OldMode: "100644", NewMode: "100644",
		BaseRole: model.RoleTest, HeadRole: model.RoleTest}
	docCh := dynamic.Change{Path: "README.md", Status: 'M', OldMode: "100644", NewMode: "100644"}
	sel2 := model.Selection{Scope: model.TierGraph, Changed: []string{"src/lib.rs", "tests/api.rs", "README.md"}}
	if ch, why := Guard(sel2, []dynamic.Change{okChange, testCh, docCh}); why != "" || len(ch) != 3 ||
		ch[0].Kind != KindLines || ch[1].Kind != KindTest || ch[2].Kind != KindDoc {
		t.Fatalf("mixed valid edits rejected: %+v %q", ch, why)
	}

	cases := []struct {
		name string
		sel  model.Selection
		ch   []dynamic.Change
	}{
		{"tier full", model.Selection{Scope: model.TierFull, Changed: []string{"src/lib.rs"}}, []dynamic.Change{okChange}},
		{"widening present", model.Selection{Scope: model.TierModule, Changed: []string{"src/lib.rs"},
			Widening: []model.Widening{{Tier: model.TierModule, Reason: model.ReasonManifestChanged, Path: "Cargo.toml"}}}, []dynamic.Change{okChange}},
		{"unclassified", baseSel, nil},
		{"added file", baseSel, []dynamic.Change{{Path: "src/new.rs", Status: 'A', NewMode: "100644", HeadRole: model.RoleSource}}},
		{"deleted file", baseSel, []dynamic.Change{{Path: "src/old.rs", Status: 'D', OldMode: "100644", BaseRole: model.RoleSource}}},
		{"mode changed", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100755", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"symlink mode", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "120000", NewMode: "120000", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"linked", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource, Linked: true}}},
		{"global", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource, Global: true}}},
		{"declared", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource, Declared: true}}},
		{"rule", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource, Rule: true}}},
		{"claimed", baseSel, []dynamic.Change{{Path: "Cargo.toml", Status: 'M', OldMode: "100644", NewMode: "100644", Claimed: true}}},
		{"build.rs", baseSel, []dynamic.Change{{Path: "build.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"nested build.rs", baseSel, []dynamic.Change{{Path: "crates/a/build.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"target dir", baseSel, []dynamic.Change{{Path: "target/gen.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"vendor dir", baseSel, []dynamic.Change{{Path: "vendor/dep/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"hidden dir", baseSel, []dynamic.Change{{Path: ".gen/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleSource}}},
		{"role mismatch", baseSel, []dynamic.Change{{Path: "src/lib.rs", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleSource, HeadRole: model.RoleTest}}},
		{"data fixture", baseSel, []dynamic.Change{{Path: "tests/fixture.json", Status: 'M', OldMode: "100644", NewMode: "100644", BaseRole: model.RoleData, HeadRole: model.RoleData}}},
		{"referenced readme", baseSel, []dynamic.Change{{Path: "README.md", Status: 'M', OldMode: "100644", NewMode: "100644", Referenced: true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, why := Guard(tc.sel, tc.ch); why == "" {
				t.Fatalf("expected Guard refusal for %s", tc.name)
			}
		})
	}
}

func TestPlainEdgeAndNarrowable(t *testing.T) {
	for _, e := range []model.Edge{
		{Kind: model.EdgeImplicit, Spec: "cargo target"},
		{Kind: model.EdgeImplicit, Spec: "links the library"},
		{Kind: model.EdgeImplicit, Spec: "dependency core"},
	} {
		if !PlainEdge(e) {
			t.Errorf("expected plain edge: %+v", e)
		}
	}
	for _, e := range []model.Edge{
		{Kind: model.EdgeInclude, Spec: "include_str!(a.txt)"},
		{Kind: model.EdgePattern, Spec: "data/**"},
		{Kind: model.EdgeImplicit, Spec: "cargo builds the binaries for it"},
		{Kind: model.EdgeImplicit, Spec: "build script"},
		{Kind: model.EdgeImplicit, Spec: "automod::dir!"},
		{Kind: model.EdgeImplicit, Spec: "package files"},
		{Kind: model.EdgeImplicit, Spec: "package file"},
		{Kind: model.EdgeImplicit, Spec: "module tree unknown: macro"},
		{Kind: model.EdgeImport, Spec: "other"},
	} {
		if PlainEdge(e) {
			t.Errorf("expected tainted edge: %+v", e)
		}
	}

	for _, id := range []string{".::lib", "crates/a::bin:cli", "crates/a::test:api"} {
		if !Narrowable(model.SelectedTest{Unit: id}, Eco) {
			t.Errorf("expected narrowable: %s", id)
		}
	}
	for _, tc := range []struct {
		t   model.SelectedTest
		eco string
	}{
		{model.SelectedTest{Unit: ".::doc"}, Eco},
		{model.SelectedTest{Unit: ".::bench:fast"}, Eco},
		{model.SelectedTest{Unit: ".::example:demo"}, Eco},
		{model.SelectedTest{Unit: ".::lib", Whole: true}, Eco},
		{model.SelectedTest{Unit: ".::lib"}, "go"},
	} {
		if Narrowable(tc.t, tc.eco) {
			t.Errorf("must not be narrowable: %+v (%s)", tc.t, tc.eco)
		}
	}
}

func TestReadsOwnSources(t *testing.T) {
	safe := memTree(map[string]string{
		"src/lib.rs":   "pub fn split_dot(s: &str) -> Vec<&str> { s.split(\".\").collect() }\n#[path = \"other.rs\"] mod other;\n",
		"src/other.rs": "pub fn ok() -> i32 { 1 }\n",
	})
	if why := ReadsOwnSources(safe, ".", []string{"src/lib.rs", "src/other.rs"}); why != "" {
		t.Fatalf("safe code falsely flagged: %s", why)
	}

	cases := map[string]string{
		"syn ref":         "use syn::File;\npub fn check() {}\n",
		"proc_macro":      "extern crate proc_macro;\n",
		"rs glob":         "pub fn check() { let _ = \"*.rs\"; }\n",
		"names own rs":    "pub fn check() { let _ = \"src/lib.rs\"; }\n",
		"fs read_dir src": "use std::fs;\npub fn check() { let _ = fs::read_dir(\"src\"); }\n",
		"unlexable":       "pub fn bad() { \"unterminated }\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			tr := memTree(map[string]string{"src/lib.rs": src})
			if why := ReadsOwnSources(tr, ".", []string{"src/lib.rs"}); why == "" {
				t.Fatalf("expected ReadsOwnSources hit for %s", name)
			}
		})
	}

	// Cross-crate workspace .rs read from crates/b referencing ../a/src/lib.rs or crates/a/src/lib.rs.
	for _, lit := range []string{"../a/src/lib.rs", "crates/a/src/lib.rs"} {
		ws := memTree(map[string]string{
			"crates/a/src/lib.rs":   "pub fn x() -> i32 { 1 }\n",
			"crates/b/tests/api.rs": "pub fn check() { let _ = \"" + lit + "\"; }\n",
		})
		if why := ReadsOwnSources(ws, "crates/b", []string{"crates/b/tests/api.rs"}); why == "" {
			t.Fatalf("expected ReadsOwnSources hit for cross-crate literal %q", lit)
		}
	}
}

func TestRecordOfFaultInjection(t *testing.T) {
	root := "/repo"
	tr := memTree(map[string]string{
		"Cargo.toml": "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
		"src/lib.rs": "use std::process::Command;\npub fn add(a: i32, b: i32) -> i32 {\n    a + b\n}\npub fn run_git() {\n    let _ = Command::new(\"git\").status();\n}\n",
		"data/a.txt": "hello\n",
	})
	tg := &Target{
		Unit:       Unit{ID: ".::lib", Dir: ".", Package: "demo", Kind: "lib"},
		Names:      []string{"t_add", "t_git"},
		Files:      []string{"/repo/Cargo.toml", "/repo/src/lib.rs"},
		TargetRoot: "/repo/src/lib.rs",
		Dirs:       []string{"/repo/src"},
	}
	baseOut := func() Outcome {
		return Outcome{
			Unit:     ".::lib#t_add",
			Name:     "t_add",
			Target:   tg,
			Ran:      true,
			Exit:     0,
			Profraws: 1,
			Lines:    map[string]LineSet{"/repo/src/lib.rs": {2: true, 3: true, 4: true, 5: false, 6: false, 7: false}},
		}
	}

	// Clean test that does NOT execute line 6 (Command::new) -> Complete & Pass!
	r := RecordOf(baseOut(), tr, root, "env1", "deadbeef", time.Now(), []string{"data/a.txt"})
	if !r.Complete || !r.Pass || r.LineCov["src/lib.rs"] != "2-4|5-7" || !slices.Contains(r.Reads, "data/a.txt") {
		t.Fatalf("expected complete record, got %+v", r)
	}

	// Test that DOES execute line 6 (Command::new) -> Incomplete!
	gitOut := baseOut()
	gitOut.Unit = ".::lib#t_git"
	gitOut.Name = "t_git"
	gitOut.Lines = map[string]LineSet{"/repo/src/lib.rs": {2: false, 3: false, 5: true, 6: true, 7: true}}
	if rg := RecordOf(gitOut, tr, root, "env1", "deadbeef", time.Now(), nil); rg.Complete || !strings.Contains(rg.Incomplete, "Command::new") {
		t.Fatalf("Command::new execution must mark incomplete, got %+v", rg)
	}

	faults := []struct {
		name   string
		mutate func(*Outcome)
		want   string
	}{
		{"timeout", func(o *Outcome) { o.TimedOut = true }, "timeout"},
		{"error", func(o *Outcome) { o.Err = "signal killed" }, "signal killed"},
		{"ignored", func(o *Outcome) { o.Ignored = true }, "test ignored"},
		{"not ran", func(o *Outcome) { o.Ran = false }, "did not run"},
		{"no profraw", func(o *Outcome) { o.Profraws = 0 }, "no profraw"},
		{"unmapped", func(o *Outcome) { o.Unmapped = []string{"/repo/src/ghost.rs"} }, "maps to no tracked"},
		{"untracked compiled", func(o *Outcome) {
			cp := *tg
			cp.Files = append(slices.Clone(tg.Files), "/repo/src/untracked.rs")
			o.Target = &cp
		}, "untracked"},
		{"outside dep", func(o *Outcome) {
			cp := *tg
			cp.Outside = []string{"builds path dependency outside the repository: /ext/Cargo.toml"}
			o.Target = &cp
		}, "outside the repository"},
		{"missing canary root", func(o *Outcome) {
			cp := *tg
			cp.TargetRoot = ""
			o.Target = &cp
		}, "canary: target root"},
		{"no executed lines canary", func(o *Outcome) {
			o.Lines = map[string]LineSet{"/repo/src/lib.rs": {2: false, 3: false}}
		}, "canary: no executed line"},
		{"covered not compiled", func(o *Outcome) {
			o.Lines["/repo/data/a.txt"] = LineSet{1: true}
		}, "not among the compiled files"},
	}
	for _, tc := range faults {
		t.Run(tc.name, func(t *testing.T) {
			o := baseOut()
			tc.mutate(&o)
			rec := RecordOf(o, tr, root, "env1", "deadbeef", time.Now(), nil)
			if rec.Complete || !strings.Contains(rec.Incomplete, tc.want) {
				t.Fatalf("fault %s: complete=%v incomplete=%q (want %q)", tc.name, rec.Complete, rec.Incomplete, tc.want)
			}
		})
	}
}

func TestNarrowMatrix(t *testing.T) {
	libBase := `pub fn add(a: i32, b: i32) -> i32 {
    a + b
}

pub fn sub(a: i32, b: i32) -> i32 {
    a - b
}
`
	libHead := strings.Replace(libBase, "a + b", "a + b + 1", 1)
	base := memTree(map[string]string{
		"Cargo.toml":   "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
		"src/lib.rs":   libBase,
		"tests/api.rs": "#[test]\nfn api_sub() {}\n",
	})
	head := memTree(map[string]string{
		"Cargo.toml":   "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
		"src/lib.rs":   libHead,
		"tests/api.rs": "#[test]\nfn api_sub() {}\n",
	})
	spans, shift, first, why := BodyGuard("src/lib.rs", []byte(libBase), []byte(libHead))
	if why != "" || shift || len(spans) != 1 {
		t.Fatalf("BodyGuard: spans=%+v shift=%v why=%q", spans, shift, why)
	}
	env := "env-rust-1"
	now := time.Now().UTC()
	deps := map[string]string{
		"Cargo.toml":   base.Key("Cargo.toml"),
		"src/lib.rs":   base.Key("src/lib.rs"),
		"tests/api.rs": base.Key("tests/api.rs"),
	}
	mkRec := func(unit string, cov string, complete, pass bool) dynamic.Record {
		return dynamic.Record{
			Eco: Eco, Unit: unit, Collector: CollectorID, Commit: "abc", Env: env,
			Deps: deps, Dirs: []string{"src"}, LineCov: map[string]string{"src/lib.rs": cov},
			Complete: complete, Pass: pass, Recorded: now,
		}
	}
	listLib := dynamic.Record{
		Eco: Eco, Unit: ".::lib", Collector: CollectorID, Commit: "abc", Env: env,
		Deps: deps, Classes: []string{"t_add", "t_fail", "t_incomplete", "t_sub"},
		Complete: true, Pass: true, Recorded: now,
	}
	listAPI := dynamic.Record{
		Eco: Eco, Unit: ".::test:api", Collector: CollectorID, Commit: "abc", Env: env,
		Deps: deps, Classes: []string{"api_sub"},
		Complete: true, Pass: true, Recorded: now,
	}
	recs := []dynamic.Record{
		listLib,
		listAPI,
		mkRec(".::lib#t_add", "1-3|5-7", true, true),         // executed add -> KEEP
		mkRec(".::lib#t_sub", "5-7|1-3", true, true),         // executed only sub -> DROP
		mkRec(".::lib#t_incomplete", "5-7|1-3", false, true), // incomplete -> KEEP
		mkRec(".::lib#t_fail", "5-7|1-3", true, false),       // failed -> KEEP
		mkRec(".::test:api#api_sub", "5-7|1-3", true, true),  // executed only sub -> DROP (0 kept -> compile-only!)
	}
	sel := model.Selection{
		Scope:   model.TierGraph,
		Changed: []string{"src/lib.rs"},
		Tests: []model.SelectedTest{
			{Unit: ".::lib", Project: ".", Runner: "cargo", Package: "demo"},
			{Unit: ".::test:api", Project: ".", Runner: "cargo", Package: "demo"},
			{Unit: ".::doc", Project: ".", Runner: "cargo", Package: "demo"}, // doc target stays untouched
		},
		IndexStats: map[string]int{"units": 3},
	}
	unitEco := map[string]string{".::lib": Eco, ".::test:api": Eco, ".::doc": Eco}
	changed := []Changed{{Path: "src/lib.rs", Kind: KindLines, Spans: spans, Shift: shift, First: first}}

	got := Narrow(sel, Params{Env: env, Records: recs, Base: base, Head: head, UnitEco: unitEco, Changed: changed})

	// The package's sources are scanned once per tree, not once per target of the package (ReadsOwnSources).
	cb, ch := &countingTree{Tree: base, reads: map[string]int{}}, &countingTree{Tree: head, reads: map[string]int{}}
	Narrow(sel, Params{Env: env, Records: recs, Base: cb, Head: ch, UnitEco: unitEco, Changed: changed})
	if cb.reads["tests/api.rs"] != 1 || ch.reads["tests/api.rs"] != 1 {
		t.Fatalf("tests/api.rs read %d times in base, %d in head; want once each", cb.reads["tests/api.rs"], ch.reads["tests/api.rs"])
	}
	if !got.Tests[0].ClassFilter || !slices.Equal(got.Tests[0].Classes, []string{"t_add", "t_fail", "t_incomplete"}) {
		t.Fatalf(".::lib got filter=%v classes=%v (%s)", got.Tests[0].ClassFilter, got.Tests[0].Classes, got.Tests[0].Dynamic)
	}
	if !got.Tests[1].ClassFilter || len(got.Tests[1].Classes) != 0 {
		t.Fatalf(".::test:api expected empty ClassFilter (compile-only), got filter=%v classes=%v (%s)", got.Tests[1].ClassFilter, got.Tests[1].Classes, got.Tests[1].Dynamic)
	}
	if got.Tests[2].ClassFilter {
		t.Fatalf(".::doc must never be narrowed")
	}
	if len(got.Narrowed) != 2 || got.IndexStats["narrowed_test_functions"] != 2 {
		t.Fatalf("narrowed=%+v stats=%+v", got.Narrowed, got.IndexStats)
	}

	// Line shift: adding a line inside add() shifts lines >= 2, so t_sub (which executed lines 5-7 >= 2) MUST be kept!
	libShifted := strings.Replace(libBase, "a + b", "let r = a + b;\n    r", 1)
	headShifted := memTree(map[string]string{
		"Cargo.toml":   "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
		"src/lib.rs":   libShifted,
		"tests/api.rs": "#[test]\nfn api_sub() {}\n",
	})
	sp2, sh2, first2, w2 := BodyGuard("src/lib.rs", []byte(libBase), []byte(libShifted))
	if w2 != "" || !sh2 || first2 != 2 {
		t.Fatalf("shift guard: sp=%+v sh=%v first=%d w=%q", sp2, sh2, first2, w2)
	}
	gotShift := Narrow(sel, Params{Env: env, Records: recs, Base: base, Head: headShifted, UnitEco: unitEco,
		Changed: []Changed{{Path: "src/lib.rs", Kind: KindLines, Spans: sp2, Shift: sh2, First: first2}}})
	if gotShift.Tests[0].ClassFilter || len(gotShift.Narrowed) != 0 {
		t.Fatalf("line shift must keep t_sub and api_sub, got narrowed=%+v", gotShift.Narrowed)
	}

	// Tainted unit stays whole.
	gotTainted := Narrow(sel, Params{Env: env, Records: recs, Base: base, Head: head, UnitEco: unitEco,
		Changed: changed, Tainted: map[string]bool{".::test:api": true}})
	if gotTainted.Tests[1].ClassFilter || !strings.Contains(gotTainted.Tests[1].Dynamic, "kept the whole target") {
		t.Fatalf("tainted target must stay whole: %+v", gotTainted.Tests[1])
	}

	// AlwaysRun on sub-unit keeps that sub-unit (here all 4 functions of .::lib are now kept, so .::lib runs unfiltered).
	selAlways := sel
	selAlways.AlwaysRun = []string{".::lib#t_sub"}
	gotAlways := Narrow(selAlways, Params{Env: env, Records: recs, Base: base, Head: head, UnitEco: unitEco, Changed: changed})
	if gotAlways.Tests[0].ClassFilter || slices.ContainsFunc(gotAlways.Narrowed, func(n model.NarrowedTest) bool { return n.Unit == ".::lib#t_sub" }) {
		t.Fatalf("AlwaysRun sub-unit must be kept: test=%+v narrowed=%+v", gotAlways.Tests[0], gotAlways.Narrowed)
	}

	// Changed KindTest file in package keeps package targets whole.
	gotTestCh := Narrow(sel, Params{Env: env, Records: recs, Base: base, Head: head, UnitEco: unitEco,
		Changed: append(slices.Clone(changed), Changed{Path: "tests/api.rs", Kind: KindTest})})
	if gotTestCh.Tests[0].ClassFilter || gotTestCh.Tests[1].ClassFilter {
		t.Fatalf("KindTest change in pkg must keep package targets whole: %+v", gotTestCh.Tests)
	}

	// New .rs file added at base in compiled dir invalidates records.
	baseExtra := memTree(map[string]string{
		"Cargo.toml":   "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
		"src/lib.rs":   libBase,
		"src/extra.rs": "pub fn e() {}\n",
		"tests/api.rs": "#[test]\nfn api_sub() {}\n",
	})
	gotNewRs := Narrow(sel, Params{Env: env, Records: recs, Base: baseExtra, Head: baseExtra, UnitEco: unitEco, Changed: changed})
	if gotNewRs.Tests[0].ClassFilter || !strings.Contains(gotNewRs.Tests[0].Dynamic, "was not there when recorded") {
		t.Fatalf("added .rs file must invalidate list record: %+v", gotNewRs.Tests[0])
	}

	// Current() reports usable passed records for --resume.
	cur := Current(recs, env, base)
	if !cur[".::lib#t_add"] || !cur[".::lib#t_sub"] || !cur[".::lib#t_incomplete"] || cur[".::lib#t_fail"] || cur[".::lib"] {
		t.Fatalf("unexpected Current: %+v", cur)
	}
}

// countingTree counts the reads of each file.
type countingTree struct {
	tree.Tree
	reads map[string]int
}

func (c *countingTree) Read(p string) ([]byte, error) {
	c.reads[p]++
	return c.Tree.Read(p)
}
