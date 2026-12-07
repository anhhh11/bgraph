package elixirdyn

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/eco/elixir"
	exscan "github.com/qxbao/bgraph/internal/scan/elixir"
	"github.com/qxbao/bgraph/internal/tree"
)

// RepoRel converts an OS file path into a clean repo-relative slash path, or "" if it lies outside root.
func RepoRel(root, raw string) string {
	if raw == "" {
		return ""
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	if ev, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = ev
	}
	p := raw
	if !filepath.IsAbs(p) {
		p = filepath.Join(absRoot, filepath.FromSlash(p))
	}
	absP, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if ev, err := filepath.EvalSymlinks(absP); err == nil {
		absP = ev
	}
	rel, err := filepath.Rel(absRoot, absP)
	if err != nil {
		return ""
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
		return ""
	}
	return path.Clean(rel)
}

func isMixIgnoredPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case "_build", "deps", ".elixir_ls", ".mix", ".hex":
			return true
		}
	}
	return false
}

// RecordOf converts one isolated collector Outcome into a dynamic.Record.
// It enforces collector ID & nonce matching, the unit canary, external port/process tracing checks,
// tracked-file checks, static-dep fail-closed inclusion, and unobserved I/O auditing across all recorded deps.
func RecordOf(o Outcome, u Unit, wt tree.Tree, root, env, commit string, now time.Time) dynamic.Record {
	r := dynamic.Record{
		Eco:       Eco,
		Unit:      u.ID,
		Collector: CollectorID,
		Commit:    commit,
		Deps:      map[string]string{},
		LineCov:   map[string]string{},
		Env:       env,
		Recorded:  now.UTC(),
	}
	var why []string
	switch {
	case o.TimedOut:
		why = append(why, "timed out")
	case o.Err != "":
		why = append(why, o.Err)
	}
	if o.ReportErr != "" {
		why = append(why, o.ReportErr)
	}

	canarySeen := false
	mergedHits := map[string]map[int]int{}
	if rep := o.Report; rep != nil {
		if rep.Collector != CollectorID {
			why = append(why, fmt.Sprintf("collector mismatch: got %q, want %q", rep.Collector, CollectorID))
		}
		if o.Nonce != "" && rep.Nonce != o.Nonce {
			why = append(why, "collector nonce mismatch")
		}
		if rep.AnotherCover {
			why = append(why, "another coverage tool active (:cover already started)")
		}
		if len(rep.PortsOpened) > 0 {
			why = append(why, "opened external port or OS command: "+strings.Join(rep.PortsOpened, ", "))
		}
		if rep.TestsRan == 0 {
			why = append(why, "zero tests ran")
		}
		if rep.TestsSkipped > 0 {
			why = append(why, "test skipped")
		}
		for _, m := range rep.UnmappedModules {
			why = append(why, "unmapped BEAM module "+m)
		}
		why = append(why, rep.Incomplete...)

		for src, pairs := range rep.LineCov {
			rel := RepoRel(root, src)
			if rel == "" || isMixIgnoredPath(rel) {
				continue
			}
			if !wt.Has(rel) {
				why = append(why, "executed untracked repository file "+rel)
				continue
			}
			if rel == u.ID {
				canarySeen = true
			}
			if mergedHits[rel] == nil {
				mergedHits[rel] = map[int]int{}
			}
			for _, pair := range pairs {
				if len(pair) != 2 || pair[0] <= 0 || pair[1] < 0 {
					why = append(why, "malformed coverage entry for "+rel)
					continue
				}
				mergedHits[rel][pair[0]] += pair[1]
			}
		}

		for _, src := range rep.LoadedSources {
			rel := RepoRel(root, src)
			if rel == "" || isMixIgnoredPath(rel) {
				continue
			}
			if !wt.Has(rel) {
				why = append(why, "loaded untracked repository file "+rel)
				continue
			}
			if rel == u.ID {
				canarySeen = true
			}
			if k := wt.Key(rel); k != "" {
				r.Deps[rel] = k
			} else {
				why = append(why, "cannot hash "+rel)
			}
		}
	} else if o.ReportErr == "" && !o.TimedOut && o.Err == "" {
		why = append(why, "missing collector report")
	}

	for rel, hits := range mergedHits {
		if k := wt.Key(rel); k != "" {
			r.Deps[rel] = k
		} else {
			why = append(why, "cannot hash "+rel)
		}
		if lc := FormatLineCov(hits); lc != "|" {
			r.LineCov[rel] = lc
		}
	}

	// Mandatory canary check: the unit's own test file must have been observed loaded or covered by the collector.
	if !canarySeen {
		why = append(why, "missing coverage canary for "+u.ID)
	}

	// Fail-closed: include statically linked repo .ex/.exs files omitted by :cover in Deps WITHOUT LineCov,
	// so any edit to an uncovered dependency keeps the test unit.
	for _, sd := range u.StaticDeps {
		if !wt.Has(sd) {
			continue
		}
		if _, ok := r.Deps[sd]; !ok {
			if k := wt.Key(sd); k != "" {
				r.Deps[sd] = k
			}
		}
	}
	if wt.Has(u.ID) {
		if _, ok := r.Deps[u.ID]; !ok {
			if k := wt.Key(u.ID); k != "" {
				r.Deps[u.ID] = k
			}
		}
	}

	// Audit every recorded Elixir dependency for unobserved I/O (File/System/Port/:os/:file/:filelib/NIF/Code.eval_*).
	depFiles := make([]string, 0, len(r.Deps))
	for f := range r.Deps {
		depFiles = append(depFiles, f)
	}
	slices.Sort(depFiles)
	for _, f := range depFiles {
		if !elixir.DynamicSource(f) {
			continue
		}
		src, err := wt.Read(f)
		if err != nil {
			why = append(why, "cannot read dependency "+f)
			continue
		}
		why = append(why, auditElixirSource(f, src)...)
	}

	why = dedupeStrings(why)
	if len(r.LineCov) == 0 {
		r.LineCov = nil
	}
	r.Pass = !o.TimedOut && o.Err == "" && o.Exit == 0 && o.Report != nil && o.Report.Passed &&
		o.Report.TestsRan > 0 && o.Report.TestsFailed == 0
	r.Complete = len(why) == 0
	r.Incomplete = strings.Join(why, "; ")
	return r
}

// auditElixirSource detects constructs in Elixir file f that BEAM :cover cannot observe:
// filesystem I/O (File, :file, :filelib, Path.wildcard, Application.app_dir, :code.priv_dir),
// OS/port/process execution (System, Port, :os, :erlang.open_port, :erlang.load_nif),
// and dynamic code loading (Code.eval_*, Code.require_file, Code.compile_*, :code.load_*).
func auditElixirSource(file string, src []byte) []string {
	lx := exscan.Lex(src)
	if lx.Uncertain {
		return []string{"uncertain scan of " + file + " (" + lx.UncertainReason + ")"}
	}
	var reasons []string
	toks := lx.Tokens
	for i := 0; i < len(toks); i++ {
		tk := toks[i]
		// Qualified or aliased Elixir module references: File, System, Port, Code, Path, Application.
		if tk.Kind == exscan.Alias {
			switch tk.Text {
			case "File":
				if isRootAlias(toks, i) && isModuleCallOrImport(toks, i) {
					reasons = append(reasons, "uses unobserved I/O (File): "+file)
				}
			case "System":
				if isRootAlias(toks, i) && isModuleCallOrImport(toks, i) {
					reasons = append(reasons, "uses unobserved I/O (System): "+file)
				}
			case "Port":
				if isRootAlias(toks, i) && isModuleCallOrImport(toks, i) {
					reasons = append(reasons, "uses unobserved I/O (Port): "+file)
				}
			case "Code":
				if isRootAlias(toks, i) && hasDotCall(toks, i, "eval_file", "eval_string", "eval_quoted", "require_file", "compile_file", "compile_string", "compile_quoted", "load_file") {
					reasons = append(reasons, "uses dynamic code loading (Code): "+file)
				}
			case "Path":
				if isRootAlias(toks, i) && hasDotCall(toks, i, "wildcard") {
					reasons = append(reasons, "uses unobserved I/O (Path.wildcard): "+file)
				}
			case "Application":
				if isRootAlias(toks, i) && hasDotCall(toks, i, "app_dir") {
					reasons = append(reasons, "uses unobserved I/O (Application.app_dir): "+file)
				}
			}
			continue
		}
		// Erlang module atom calls: :os, :file, :filelib, :erlang.open_port/load_nif, :code.load_*/priv_dir.
		if tk.Kind == exscan.Atom {
			switch tk.Decoded {
			case "os":
				if hasDotCallAny(toks, i) || isApplyArg(toks, i) {
					reasons = append(reasons, "uses unobserved I/O (:os): "+file)
				}
			case "file", "filelib":
				if hasDotCallAny(toks, i) || isApplyArg(toks, i) {
					reasons = append(reasons, "uses unobserved I/O (:"+tk.Decoded+"): "+file)
				}
			case "erlang":
				if hasDotCall(toks, i, "open_port", "load_nif") || isApplyArg(toks, i) {
					reasons = append(reasons, "uses unobserved native/port I/O (:erlang): "+file)
				}
			case "code":
				if hasDotCall(toks, i, "load_file", "load_abs", "load_binary", "priv_dir") || isApplyArg(toks, i) {
					reasons = append(reasons, "uses dynamic code/priv loading (:code): "+file)
				}
			}
		}
	}
	return dedupeStrings(reasons)
}

// isRootAlias reports whether toks[i] is NOT a sub-segment of a dotted module like `MyApp.File`.
func isRootAlias(toks []exscan.Token, i int) bool {
	if i == 0 {
		return true
	}
	prev := toks[i-1]
	if prev.Kind == exscan.Punct && prev.Text == "." {
		// Allow `Elixir.File` (root Elixir prefix).
		if i >= 2 && toks[i-2].Kind == exscan.Alias && toks[i-2].Text == "Elixir" {
			return i == 2 || toks[i-3].Kind != exscan.Punct || toks[i-3].Text != "."
		}
		return false
	}
	return true
}

// isModuleCallOrImport reports whether toks[i] (an Alias like File/System/Port) is called via `.fn`, aliased, imported, or passed to apply/Kernel.
func isModuleCallOrImport(toks []exscan.Token, i int) bool {
	if hasDotCallAny(toks, i) {
		return true
	}
	// Check `alias File`, `import File`, `require File`, `apply(File, ...)`.
	if i > 0 && toks[i-1].Kind == exscan.Word {
		switch toks[i-1].Text {
		case "alias", "import", "require", "defdelegate":
			return true
		}
	}
	// Check `apply(File, ...)` or `Kernel.apply(File, ...)`.
	return isApplyArg(toks, i)
}

func isApplyArg(toks []exscan.Token, i int) bool {
	return i >= 2 && toks[i-1].Kind == exscan.Punct && toks[i-1].Text == "(" && toks[i-2].Kind == exscan.Word && toks[i-2].Text == "apply"
}

func hasDotCallAny(toks []exscan.Token, i int) bool {
	return i+2 < len(toks) && toks[i+1].Kind == exscan.Punct && toks[i+1].Text == "." && toks[i+2].Kind == exscan.Word
}

func hasDotCall(toks []exscan.Token, i int, names ...string) bool {
	if !hasDotCallAny(toks, i) {
		return false
	}
	return slices.Contains(names, toks[i+2].Text)
}

func dedupeStrings(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
