package rustdyn

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/qxbao/bgraph/internal/classify"
	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/rust"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

// Kind is how the Rust layer treats a changed file.
type Kind byte

const (
	// KindLines: a Rust source file whose every change lies inside eligible concrete function bodies (BodyGuard passed): a test
	// function whose binary compiles it is kept only when it executed a changed function, cannot be judged, or is exposed to the
	// line shift.
	KindLines Kind = 'L'
	// KindTest: a test-only Rust file (e.g. integration tests under tests/): its package's targets stay whole so edited or added
	// test helpers and assertions are never skipped.
	KindTest Kind = 'T'
	// KindDoc: an unreferenced documentation file: a test function is kept when its binary depends on it.
	KindDoc Kind = 'D'
)

// Changed is one changed file as the Rust layer treats it.
type Changed struct {
	Path  string
	Kind  Kind
	Spans []Span // KindLines: changed concrete functions (base spans)
	Shift bool   // KindLines: change alters the file's line count
	First int    // KindLines: first base line whose number moves
}

// docFile matches an unreferenced documentation or harmless file with no roles, rules, globals or claims.
func docFile(c dynamic.Change) bool {
	return (classify.Doc(c.Path) || classify.Harmless(c.Path)) && !c.Referenced && !c.OtherRole && !c.Rule && !c.Declared &&
		!c.Global && !c.Claimed && c.BaseRole == "" && c.HeadRole == ""
}

func roleName(r model.Role) string {
	if r == "" {
		return "none"
	}
	return string(r)
}

func excludedDir(p string) bool {
	parts := strings.Split(p, "/")
	for _, s := range parts[:len(parts)-1] {
		if s == "target" || s == "vendor" || strings.HasPrefix(s, ".") {
			return true
		}
	}
	return false
}

// Guard returns "" when the Rust layer may narrow sel at all, otherwise the reason, and how each changed file is treated.
// Any widening refuses: a manifest (Cargo.toml), lockfile (Cargo.lock), .cargo/config, rust-toolchain, unresolved include! or
// global change widens and is never narrowed.
func Guard(sel model.Selection, changes []dynamic.Change) ([]Changed, string) {
	if sel.Scope == model.TierFull {
		return nil, "the selection is full (never narrowed)"
	}
	for _, w := range sel.Widening {
		return nil, fmt.Sprintf("widening %s on %s (a manifest, lockfile, unresolved import or global change)", w.Reason, w.Path)
	}
	if len(changes) == 0 || len(changes) != len(sel.Changed) {
		return nil, "the change set is not classified"
	}
	var out []Changed
	for _, c := range changes {
		var why string
		switch {
		case c.Status != 'M':
			why = fmt.Sprintf("status %c (only modifications of existing files: an addition can add a test or module, a deletion or rename changes what is compiled)", c.Status)
		case c.OldMode != c.NewMode:
			why = fmt.Sprintf("mode changed %s -> %s", c.OldMode, c.NewMode)
		case c.NewMode != "100644" && c.NewMode != "100755":
			why = "mode " + c.NewMode + " is not a regular file"
		case c.Linked:
			why = "read through a symbolic link"
		case c.Global:
			why = "global input"
		case c.Declared:
			why = "named by a bgraph.toml [[config]] or [[dynamic]] declaration"
		case c.Rule:
			why = "named by a bgraph.toml [[rule]] (its targets are not narrowed)"
		case c.Claimed:
			why = "claimed as a manifest, lockfile or other build input"
		case path.Ext(c.Path) == ".rs":
			if path.Base(c.Path) == "build.rs" {
				why = "build script (runs at compile time; never narrowed)"
				break
			}
			if excludedDir(c.Path) {
				why = "a .rs file under target, vendor or a hidden directory"
				break
			}
			switch {
			case c.BaseRole == model.RoleTest && c.HeadRole == model.RoleTest:
				out = append(out, Changed{Path: c.Path, Kind: KindTest})
			case c.BaseRole == model.RoleSource && c.HeadRole == model.RoleSource:
				out = append(out, Changed{Path: c.Path, Kind: KindLines})
			default:
				why = fmt.Sprintf("role %s/%s at base/head is neither source nor test", roleName(c.BaseRole), roleName(c.HeadRole))
			}
		case docFile(c):
			out = append(out, Changed{Path: c.Path, Kind: KindDoc})
		default:
			why = "not a Rust source file nor an unreferenced documentation file (manifests, lockfiles, build configs, fixtures and non-Rust sources refuse)"
		}
		if why != "" {
			return nil, c.Path + ": " + why
		}
	}
	return out, ""
}

// Refine applies BodyGuard to every KindLines Rust source file in changed (both versions read from base and head).
func Refine(changed []Changed, base, head tree.Tree) ([]Changed, string) {
	out := slices.Clone(changed)
	for i, c := range out {
		if c.Kind != KindLines {
			continue
		}
		b, err1 := base.Read(c.Path)
		h, err2 := head.Read(c.Path)
		if err1 != nil || err2 != nil {
			return nil, c.Path + ": cannot read both versions"
		}
		spans, shift, first, why := BodyGuard(c.Path, b, h)
		if why != "" {
			return nil, c.Path + ": " + why
		}
		out[i].Spans, out[i].Shift, out[i].First = spans, shift, first
	}
	return out, ""
}

// PlainEdge reports whether a static graph edge is one that LLVM line coverage records judge: target-owned source files
// ("cargo target"), linking the package's library ("links the library"), or workspace/path crate dependencies ("dependency ...").
// Every other edge (include!/include_str!/include_bytes!, build scripts, cargo builds the binaries for it / CARGO_BIN_EXE_*,
// automod::dir!, unknown module trees, unowned package/test files, directory patterns, other ecosystems) taints the target so it
// stays whole.
func PlainEdge(e model.Edge) bool {
	if e.Kind != model.EdgeImplicit {
		return false
	}
	switch e.Spec {
	case "cargo target", "links the library":
		return true
	}
	return strings.HasPrefix(e.Spec, "dependency ")
}

// Narrowable reports whether the Rust layer handles selected unit t: a lib, bin or integration test target (not whole-suite,
// doc-tests, benchmarks or examples).
func Narrowable(t model.SelectedTest, ecoName string) bool {
	if ecoName != Eco || t.Whole {
		return false
	}
	_, kind, _, ok := rust.ParseUnitID(t.Unit)
	if !ok {
		return false
	}
	switch kind {
	case rust.KindLib, rust.KindBin, rust.KindTest:
		return true
	}
	return false
}

// SubID returns the sub-unit ID of test function name of target unit: "<unit>#<name>".
func SubID(unit, name string) string { return unit + "#" + name }

// Params is what Narrow needs besides the selection.
type Params struct {
	Env     string // environment fingerprint at the base
	Records []dynamic.Record
	Base    tree.Tree
	Head    tree.Tree
	UnitEco map[string]string
	Changed []Changed       // Guard's classification, refined
	Tainted map[string]bool // units reached from a changed file through an edge PlainEdge rejects (kept whole)
}

func latest(recs []dynamic.Record, env string) map[string]dynamic.Record {
	byUnit := map[string]dynamic.Record{}
	for _, r := range recs {
		if r.Eco != Eco || r.Env != env {
			continue
		}
		if cur, ok := byUnit[r.Unit]; !ok || !r.Recorded.Before(cur.Recorded) {
			byUnit[r.Unit] = r
		}
	}
	return byUnit
}

// Current returns the sub-unit IDs of the test functions whose latest record for environment env is still current in tree t:
// made by this collector, passed, every dependency unchanged in t and every compiled directory holding the same .rs files.
func Current(recs []dynamic.Record, env string, t tree.Tree) map[string]bool {
	out := map[string]bool{}
	var rsByDir map[string][]string
	for unit, r := range latest(recs, env) {
		if !strings.Contains(unit, "#") || r.Collector != CollectorID || !r.Pass || len(r.Deps) == 0 {
			continue
		}
		stale := false
		for f, k := range r.Deps {
			if !t.Has(f) || t.Key(f) != k {
				stale = true
				break
			}
		}
		if stale {
			continue
		}
		if rsByDir == nil {
			rsByDir = indexRsByDir(t)
		}
		if sameRsFiles(r, rsByDir) == "" {
			out[unit] = true
		}
	}
	return out
}

func indexRsByDir(t tree.Tree) map[string][]string {
	m := map[string][]string{}
	for _, f := range t.Files() {
		if strings.HasSuffix(f, ".rs") && !underTargetDir(f) {
			m[path.Dir(f)] = append(m[path.Dir(f)], f)
		}
	}
	return m
}

// sameTargetRsFiles ensures no tracked .rs file was added under pkgDir since the test-list record was made (an added .rs file
// could declare new #[test] functions).
func sameTargetRsFiles(cl dynamic.Record, base tree.Tree, pkgDir string) string {
	files := TargetRsFiles(base, pkgDir)
	for _, f := range files {
		if _, ok := cl.Deps[f]; !ok {
			return "Rust file " + f + " was not there when recorded"
		}
	}
	n := 0
	for d := range cl.Deps {
		if strings.HasSuffix(d, ".rs") && !underTargetDir(d) && eco.Within(d, pkgDir) {
			n++
		}
	}
	if n != len(files) {
		return fmt.Sprintf("%d Rust files in %s when recorded, %d at the base", n, pkgDir, len(files))
	}
	return ""
}

// sameRsFiles checks that every directory in r.Dirs holds at the base only .rs files the record lists.
func sameRsFiles(r dynamic.Record, rsByDir map[string][]string) string {
	for _, d := range r.Dirs {
		for _, f := range rsByDir[d] {
			if _, ok := r.Deps[f]; !ok {
				return "Rust file " + f + " was not there when recorded"
			}
		}
	}
	return ""
}

// fsReadIdents are identifiers indicating a Rust file interacts with the filesystem or package directory.
var fsReadIdents = map[string]bool{
	"fs":                 true,
	"read_dir":           true,
	"read_to_string":     true,
	"File":               true,
	"Path":               true,
	"PathBuf":            true,
	"walkdir":            true,
	"WalkDir":            true,
	"glob":               true,
	"CARGO_MANIFEST_DIR": true,
}

// ReadsOwnSources reports why the Rust files of a target under pkgDir in t may read the package's own .rs sources as data
// ("" when nothing says so): a file fails to lex, references syn / proc_macro / proc_macro2, has a *.rs glob or string literal
// naming a .rs file of pkgDir, or combines filesystem APIs with ".", "./", "src" or "src/". Coverage does not observe file reads.
func ReadsOwnSources(t tree.Tree, pkgDir string, files []string) string {
	if t == nil {
		return ""
	}
	for _, f := range files {
		if !t.Has(f) {
			continue
		}
		src, err := t.Read(f)
		if err != nil {
			return "cannot read " + f
		}
		toks, _, reason := lexRust(src)
		if reason != "" {
			return f + " does not lex: " + reason
		}
		hasFS := false
		for _, tk := range toks {
			if tk.kind == tkIdent && fsReadIdents[tk.text] {
				hasFS = true
				break
			}
			if tk.kind == tkStr && unquoteRsStr(tk.text) == "CARGO_MANIFEST_DIR" {
				hasFS = true
				break
			}
		}
		for i, tk := range toks {
			if tk.kind == tkIdent {
				switch tk.text {
				case "syn", "proc_macro", "proc_macro2":
					if i+2 < len(toks) && isPunct(toks[i+1], ":") && isPunct(toks[i+2], ":") ||
						(i > 0 && isIdent(toks[i-1], "use")) ||
						(i > 1 && isIdent(toks[i-2], "extern") && isIdent(toks[i-1], "crate")) {
						return fmt.Sprintf("%s:%d: references %s", f, tk.line, tk.text)
					}
				}
				continue
			}
			if tk.kind != tkStr {
				continue
			}
			// `#[path = "foo.rs"]` is a module path attribute, not a runtime data read.
			if i >= 2 && isIdent(toks[i-2], "path") && isPunct(toks[i-1], "=") {
				continue
			}
			v := strings.ReplaceAll(unquoteRsStr(tk.text), "\\", "/")
			s := strings.TrimPrefix(v, "./")
			switch {
			case s == "*.rs" || (strings.HasSuffix(s, ".rs") && strings.ContainsAny(s, "*?[")):
				return fmt.Sprintf("%s:%d: string literal %q", f, tk.line, v)
			case hasFS && (v == "." || v == "./" || s == "src" || s == "src/"):
				return fmt.Sprintf("%s:%d: string literal %q with filesystem API", f, tk.line, v)
			case strings.HasSuffix(s, ".rs") && s != "" && !strings.HasPrefix(s, "/"):
				cand := path.Join(pkgDir, s)
				candRel := path.Join(path.Dir(f), s)
				if t.Has(cand) || t.Has(candRel) || t.Has(s) {
					return fmt.Sprintf("%s:%d: string literal %q names a Rust file of the repository", f, tk.line, v)
				}
			}
		}
	}
	return ""
}

// keepReason returns why usable record rec of a test function keeps it for the changed files, "" when none of the changed
// functions it compiled ran and no line it executed moves.
func keepReason(rec dynamic.Record, changed []Changed) string {
	for _, c := range changed {
		if _, ok := rec.Deps[c.Path]; !ok {
			continue // neither compiled into the binary nor among the target's data files
		}
		switch c.Kind {
		case KindDoc:
			return "its record depends on the changed file " + c.Path
		case KindTest:
			return "its record depends on the changed test file " + c.Path
		}
		if slices.Contains(rec.Reads, c.Path) {
			continue // a .rs file not compiled into this target binary
		}
		tbl, ok := rec.LineCov[c.Path]
		if !ok {
			return "its test binary compiles " + c.Path + " without coverage: the change cannot be judged"
		}
		ls, ok := ParseLineTable(tbl)
		if !ok {
			return "malformed line table for " + c.Path
		}
		for _, s := range c.Spans {
			inst, ran := false, false
			for l := s.From; l <= s.To; l++ {
				if e, ok := ls[l]; ok {
					inst = true
					ran = ran || e
				}
			}
			if ran {
				return fmt.Sprintf("executed the changed function %s (%s:%d)", s.What, c.Path, s.From)
			}
			if !inst {
				return fmt.Sprintf("%s:%d: the changed function %s has no coverage block in the record: the change cannot be judged", c.Path, s.From, s.What)
			}
		}
		if c.Shift {
			for l, e := range ls {
				if e && l >= c.First {
					return fmt.Sprintf("executed %s:%d, at or below the first moved line %d: the change shifts its line numbers", c.Path, l, c.First)
				}
			}
		}
	}
	return ""
}

// Narrow applies the Rust layer to sel: every selected narrowable Cargo target (lib, bin, integration test) with a usable
// test-list record runs only the test functions without a usable record and those whose record keeps them for the changed files.
// The target stays selected (it is still compiled via `cargo test --no-run` when none runs); removed test functions are listed
// in Narrowed as "<unit>#<name>". Call only after Guard and Refine passed.
func Narrow(sel model.Selection, p Params) model.Selection {
	always := dynamic.AlwaysRun(sel)
	var testFiles []string
	var fns []string
	for _, c := range p.Changed {
		if c.Kind == KindTest {
			testFiles = append(testFiles, c.Path)
		}
		for _, s := range c.Spans {
			fns = append(fns, fmt.Sprintf("%s (%s:%d)", s.What, c.Path, s.From))
		}
	}
	byUnit := latest(p.Records, p.Env)
	rsByDir := indexRsByDir(p.Base)
	bp := dynamic.Params{Eco: Eco, Collector: CollectorID, Env: p.Env, BaseOID: func(f string) string {
		if !p.Base.Has(f) {
			return ""
		}
		return p.Base.Key(f)
	}}

	out := sel
	out.Tests = slices.Clone(sel.Tests)
	out.Narrowed = slices.Clone(sel.Narrowed)
	removedTotal := 0
	// The targets of a package (lib, bins, integration tests) share its directory: scan each tree's sources once per directory.
	type readsKey struct {
		head bool
		dir  string
	}
	readsCache := map[readsKey]string{}
	readsOwn := func(head bool, dir string) string {
		k := readsKey{head, dir}
		if why, ok := readsCache[k]; ok {
			return why
		}
		t := p.Base
		if head {
			t = p.Head
		}
		why := ReadsOwnSources(t, dir, TargetRsFiles(t, dir))
		readsCache[k] = why
		return why
	}
	for i, t := range out.Tests {
		if !Narrowable(t, p.UnitEco[t.Unit]) {
			continue
		}
		dir, _, _, _ := rust.ParseUnitID(t.Unit)
		keep := func(why string) { out.Tests[i].Dynamic = "Rust layer kept the whole target: " + why }
		if always[t.Unit] {
			keep("always run (previously failed)")
			continue
		}
		if tf := changedTestInPkg(testFiles, dir); tf != "" {
			keep("its test file " + tf + " changed")
			continue
		}
		if p.Tainted[t.Unit] {
			keep("the static graph reaches it from a changed file through an include!, build script, binary-dependency or unowned-file edge")
			continue
		}
		if why := readsOwn(false, dir); why != "" {
			keep("its tests may read the package's Rust sources as data (" + why + ")")
			continue
		}
		if why := readsOwn(true, dir); why != "" {
			keep("its tests may read the package's Rust sources as data (" + why + ")")
			continue
		}
		cl, ok := byUnit[t.Unit]
		if !ok {
			keep("no test-list record for the current environment")
			continue
		}
		if why := dynamic.Usable(cl, nil, bp); why != "" {
			keep("test list not usable: " + why)
			continue
		}
		if why := sameTargetRsFiles(cl, p.Base, dir); why != "" {
			keep("test list not usable: " + why)
			continue
		}
		if len(cl.Classes) == 0 {
			keep("no test function listed")
			continue
		}

		var run []string
		var removed []model.NarrowedTest
		for _, name := range cl.Classes {
			sub := SubID(t.Unit, name)
			if always[sub] {
				run = append(run, name)
				continue
			}
			r, ok := byUnit[sub]
			if !ok || dynamic.Usable(r, nil, bp) != "" || sameRsFiles(r, rsByDir) != "" || keepReason(r, p.Changed) != "" {
				run = append(run, name)
				continue
			}
			what := "none of the changed files"
			if len(fns) > 0 {
				what = fmt.Sprintf("none of the %d changed functions (%s), and no line that moves", len(fns), strings.Join(firstNs(fns, 5), ", "))
			}
			removed = append(removed, model.NarrowedTest{Unit: sub, Recorded: r.Recorded, Commit: r.Commit,
				Reason: fmt.Sprintf("record by %s: executed %s", r.Collector, what)})
		}
		if len(removed) == 0 {
			out.Tests[i].Dynamic = fmt.Sprintf("Rust layer: all %d test functions run (each executed a changed function or has no usable record)", len(cl.Classes))
			continue
		}
		sort.Strings(run)
		out.Tests[i].ClassFilter = true
		out.Tests[i].Classes = run
		if len(run) == 0 {
			out.Tests[i].Dynamic = fmt.Sprintf("Rust layer: none of %d test functions runs; the target is still compiled (cargo test --no-run)", len(cl.Classes))
		} else {
			out.Tests[i].Dynamic = fmt.Sprintf("Rust layer: %d of %d test functions run", len(run), len(cl.Classes))
		}
		out.Narrowed = append(out.Narrowed, removed...)
		removedTotal += len(removed)
	}
	if removedTotal > 0 && out.IndexStats != nil {
		st := make(map[string]int, len(out.IndexStats)+1)
		for k, v := range out.IndexStats {
			st[k] = v
		}
		st["narrowed_test_functions"] = removedTotal
		out.IndexStats = st
	}
	return out
}

func changedTestInPkg(testFiles []string, pkgDir string) string {
	for _, tf := range testFiles {
		if eco.Within(tf, pkgDir) {
			return tf
		}
	}
	return ""
}

func firstNs(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(slices.Clone(s[:n]), fmt.Sprintf("+%d more", len(s)-n))
}
