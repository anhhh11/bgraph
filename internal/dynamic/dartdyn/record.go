package dartdyn

import (
	"bytes"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/eco/dart"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/pathx"
	dartscan "github.com/qxbao/bgraph/internal/scan/dart"
	"github.com/qxbao/bgraph/internal/tree"
)

// RepoRel converts an OS file path or file:// URI into a clean repo-relative slash path, or "" if it lies outside root.
func RepoRel(root, raw string) string {
	if raw == "" {
		return ""
	}
	p := raw
	if strings.HasPrefix(p, "file://") {
		var err error
		p, err = fileURIToPath(p)
		if err != nil {
			return ""
		}
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	absRoot = pathx.Real(absRoot)
	absP, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	// The file itself may be gone (a generated file deleted since): resolve its longest existing ancestor.
	absP = pathx.Real(absP)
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

func mapCoverageSource(root string, pc *PackageConfig, src string) (rel string, inRepo bool) {
	if strings.HasPrefix(src, "dart:") {
		return "", false
	}
	if strings.HasPrefix(src, "package:") {
		abs, ok := pc.ResolvePackageURI(src)
		if !ok {
			return "", false
		}
		rel = RepoRel(root, abs)
		return rel, rel != ""
	}
	rel = RepoRel(root, src)
	return rel, rel != ""
}

// RecordOf turns one Outcome into a dynamic.Record (docs/dynamic-layer.md §14.3).
// It enforces the mandatory canary, maps VM JSON or Flutter LCOV coverage into Deps and LineCov, adds statically imported
// repo .dart files omitted by coverage without LineCov (fail-closed), and audits every recorded dependency for untraceable
// runtime I/O (dart:io, dart:ffi, dart:isolate, dart:mirrors, Flutter asset/golden bundles).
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
	if len(o.Reporter.NonVMPlatforms) > 0 {
		why = append(why, "non-VM test platform "+strings.Join(o.Reporter.NonVMPlatforms, ",")+" (VM coverage unavailable)")
	}
	if o.CoverageErr != "" {
		why = append(why, o.CoverageErr)
	}
	if o.Reporter.Events == 0 {
		why = append(why, "missing JSON reporter output")
	} else if !o.Reporter.Done {
		why = append(why, "test runner did not finish cleanly")
	} else if o.Reporter.Ran == 0 {
		why = append(why, "zero tests ran")
	}

	mergedHits := map[string]map[int]int{}
	for src, hits := range o.Coverage {
		rel, inRepo := mapCoverageSource(root, u.PkgConfig, src)
		if !inRepo {
			continue
		}
		if isDartToolPath(rel) {
			continue
		}
		if !wt.Has(rel) {
			why = append(why, "executed untracked repository file "+rel)
			continue
		}
		if mergedHits[rel] == nil {
			mergedHits[rel] = map[int]int{}
		}
		for ln, cnt := range hits {
			mergedHits[rel][ln] += cnt
		}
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

	// Mandatory canary check: the unit's own test file must have been observed executing.
	switch o.CoverageFormat {
	case "lcov":
		if !suiteMatchesUnit(o.Reporter.Suites, u) {
			why = append(why, "missing test suite canary for "+u.ID)
		}
		if len(o.Coverage) == 0 && hasLibStaticDep(u.StaticDeps) {
			why = append(why, "empty LCOV coverage report for "+u.ID)
		}
		if wt.Has(u.ID) {
			if k := wt.Key(u.ID); k != "" {
				r.Deps[u.ID] = k
			}
		}
	default: // "vm-json"
		if !hasExecutedLine(mergedHits[u.ID]) {
			why = append(why, "missing coverage canary for "+u.ID)
		}
	}

	// Fail-closed: include any statically imported repo .dart file omitted by coverage (e.g. conditional/deferred imports or
	// Flutter test helpers outside lib/) in Deps WITHOUT a LineCov entry so any edit to it keeps the unit.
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
	// Ensure the unit's own file is always hashed in Deps when present in the tree.
	if wt.Has(u.ID) {
		if _, ok := r.Deps[u.ID]; !ok {
			if k := wt.Key(u.ID); k != "" {
				r.Deps[u.ID] = k
			}
		}
	}

	// Audit every recorded Dart dependency for untraceable runtime I/O (dart:io, dart:ffi, dart:isolate, dart:mirrors,
	// Flutter assets/goldens) so Dart VM coverage never hides a text file read or native/process/isolate side effect.
	depFiles := make([]string, 0, len(r.Deps))
	for f := range r.Deps {
		depFiles = append(depFiles, f)
	}
	slices.Sort(depFiles)
	for _, f := range depFiles {
		if !dart.DynamicSource(f) {
			continue
		}
		src, err := wt.Read(f)
		if err != nil {
			why = append(why, "cannot read dependency "+f)
			continue
		}
		why = append(why, auditDartSource(f, src)...)
		// package:coverage drops the lines these markers name from the report (Flutter's LCOV applies them), so an executed
		// line could look unexecuted or uninstrumented and an edit to it would be narrowed away.
		if bytes.Contains(src, []byte("coverage:ignore")) {
			why = append(why, "coverage:ignore markers hide lines from coverage: "+f)
		}
	}

	why = dedupeStrings(why)
	if len(r.LineCov) == 0 {
		r.LineCov = nil
	}
	r.Pass = !o.TimedOut && o.Err == "" && o.Exit == 0 && o.Reporter.Done && o.Reporter.Success && !o.Reporter.LoadFailed &&
		o.Reporter.Ran > 0 && o.Reporter.Failed == 0
	r.Complete = len(why) == 0
	r.Incomplete = strings.Join(why, "; ")
	return r
}

func isDartToolPath(rel string) bool {
	return rel == ".dart_tool" || strings.HasPrefix(rel, ".dart_tool/") || strings.Contains(rel, "/.dart_tool/")
}

func hasExecutedLine(hits map[int]int) bool {
	for _, cnt := range hits {
		if cnt > 0 {
			return true
		}
	}
	return false
}

func suiteMatchesUnit(suites []SuiteInfo, u Unit) bool {
	wantRel := relToProject(u.Project, u.ID)
	for _, s := range suites {
		sp := filepath.ToSlash(strings.TrimSpace(s.Path))
		if sp == "" {
			continue
		}
		if path.Clean(sp) == path.Clean(u.ID) || (wantRel != "" && path.Clean(sp) == path.Clean(wantRel)) ||
			strings.HasSuffix(sp, "/"+u.ID) || (wantRel != "" && strings.HasSuffix(sp, "/"+wantRel)) {
			return true
		}
	}
	return false
}

func hasLibStaticDep(deps []string) bool {
	for _, d := range deps {
		if strings.HasPrefix(d, "lib/") || strings.Contains(d, "/lib/") {
			return true
		}
	}
	return false
}

// untraceablePackages are external pub packages whose APIs perform runtime filesystem, process, native, or golden I/O
// unobserved by Dart VM coverage.
var untraceableIOPackages = []string{
	"file/",
	"io/",
	"process/",
	"test_process/",
	"cli_util/",
	"universal_io/",
	"cross_file/",
	"flutter_goldens/",
}

// sourceReadingPackages are external pub packages that read Dart sources, generated outputs or golden images from disk
// (static analysis, code-generation test harnesses, golden-file toolkits): what they read is not executed, so VM coverage
// does not see it.
var sourceReadingPackages = []string{
	"analyzer/",
	"analyzer_plugin/",
	"analyzer_testing/",
	"build/",
	"build_runner/",
	"build_runner_core/",
	"build_test/",
	"source_gen/",
	"source_gen_test/",
	"golden_toolkit/",
	"alchemist/",
}

// flutterAssetIdents are identifiers indicating Flutter asset bundle or golden file I/O unobserved by VM coverage.
var flutterAssetIdents = map[string]bool{
	"rootBundle":           true,
	"AssetBundle":          true,
	"PlatformAssetBundle":  true,
	"NetworkAssetBundle":   true,
	"DefaultAssetBundle":   true,
	"matchesGoldenFile":    true,
	"goldenFileComparator": true,
	"LocalFileComparator":  true,
}

// auditDartSource returns incomplete reasons for any construct in Dart file f that Dart VM coverage cannot observe
// (dart:io filesystem/process I/O, dart:ffi native calls, dart:isolate / spawnUri, dart:mirrors, Flutter asset/golden I/O).
func auditDartSource(file string, src []byte) []string {
	var reasons []string
	res := dartscan.Scan(src)
	if res.Uncertain {
		reasons = append(reasons, "uncertain scan of "+file+" ("+res.UncertainReason+")")
	}
	for _, im := range res.Imports {
		switch im.Kind {
		case model.ImportDartProcess:
			reasons = append(reasons, "uses dart:io or process I/O (unobserved by Dart VM coverage): "+file)
		case model.ImportDartLoad:
			reasons = append(reasons, "spawns isolate or loads dynamic URI (unobserved by Dart VM coverage): "+file)
		case model.ImportDartImport, model.ImportDartExport:
			u, err := url.PathUnescape(im.Spec)
			if err != nil || u != im.Spec || strings.ContainsRune(u, '\x00') {
				reasons = append(reasons, "escaped import URI (unobserved by Dart VM coverage): "+file)
				continue
			}
			low := strings.ToLower(u)
			switch {
			case low == "dart:io" || low == "dart:cli":
				reasons = append(reasons, "uses dart:io or process I/O (unobserved by Dart VM coverage): "+file)
			case low == "dart:ffi":
				reasons = append(reasons, "uses dart:ffi (native code is unobserved by Dart VM coverage): "+file)
			case low == "dart:isolate":
				reasons = append(reasons, "spawns isolate or loads dynamic URI (unobserved by Dart VM coverage): "+file)
			case low == "dart:mirrors":
				reasons = append(reasons, "uses dart:mirrors (reflection is unobserved by Dart VM coverage): "+file)
			case strings.HasPrefix(low, "package:"):
				rest := strings.TrimPrefix(low, "package:")
				if strings.HasPrefix(rest, "ffi/") {
					reasons = append(reasons, "uses dart:ffi (native code is unobserved by Dart VM coverage): "+file)
				} else {
					for _, pfx := range untraceableIOPackages {
						if strings.HasPrefix(rest, pfx) {
							reasons = append(reasons, "uses dart:io or process I/O (unobserved by Dart VM coverage): "+file)
							break
						}
					}
					for _, pfx := range sourceReadingPackages {
						if strings.HasPrefix(rest, pfx) {
							reasons = append(reasons, "reads sources or goldens through package:"+strings.TrimSuffix(pfx, "/")+" (unobserved by Dart VM coverage): "+file)
							break
						}
					}
				}
			}
		}
	}
	lx := dartscan.Lex(src)
	if lx.Problem != "" && !res.Uncertain {
		reasons = append(reasons, "uncertain scan of "+file+" ("+lx.Problem+")")
	}
	for _, seg := range lx.Segments {
		for _, tok := range seg {
			if tok.Kind == dartscan.Word && flutterAssetIdents[tok.Text] {
				reasons = append(reasons, "reads Flutter assets or goldens (unobserved by Dart VM coverage): "+file)
				goto doneTokens
			}
		}
	}
doneTokens:
	return dedupeStrings(reasons)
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
