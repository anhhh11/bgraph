package rustdyn

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// CargoArtifact is one "compiler-artifact" message from `cargo test --no-run --message-format=json-render-diagnostics`.
type CargoArtifact struct {
	PackageID    string
	ManifestPath string
	TargetName   string
	TargetKinds  []string
	TargetSrc    string
	ProfileTest  bool
	Filenames    []string
	Executable   string
}

type cargoMsg struct {
	Reason       string `json:"reason"`
	PackageID    string `json:"package_id"`
	ManifestPath string `json:"manifest_path"`
	Target       *struct {
		Kind    []string `json:"kind"`
		Name    string   `json:"name"`
		SrcPath string   `json:"src_path"`
	} `json:"target"`
	Profile *struct {
		Test bool `json:"test"`
	} `json:"profile"`
	Filenames  []string `json:"filenames"`
	Executable string   `json:"executable"`
	Success    *bool    `json:"success"`
}

// ParseCargoArtifacts parses Cargo's JSON message stream (`--message-format=json*`) and returns every compiler-artifact
// message. An error is returned on malformed JSON lines or when Cargo emits build-finished with success=false.
func ParseCargoArtifacts(data []byte) ([]CargoArtifact, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var out []CargoArtifact
	for sc.Scan() {
		l := bytes.TrimSpace(sc.Bytes())
		if len(l) == 0 {
			continue
		}
		if l[0] != '{' {
			continue
		}
		var m cargoMsg
		if err := json.Unmarshal(l, &m); err != nil {
			return nil, fmt.Errorf("malformed cargo json line: %w", err)
		}
		switch m.Reason {
		case "compiler-artifact":
			if m.Target == nil {
				continue
			}
			a := CargoArtifact{
				PackageID:    m.PackageID,
				ManifestPath: m.ManifestPath,
				TargetName:   m.Target.Name,
				TargetKinds:  m.Target.Kind,
				TargetSrc:    m.Target.SrcPath,
				Filenames:    m.Filenames,
				Executable:   m.Executable,
			}
			if m.Profile != nil {
				a.ProfileTest = m.Profile.Test
			}
			out = append(out, a)
		case "build-finished":
			if m.Success != nil && !*m.Success {
				return nil, fmt.Errorf("cargo reported build-finished success=false")
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading cargo output: %w", err)
	}
	return out, nil
}

// depInfoCandidates returns candidate `.d` dep-info file paths for a Cargo artifact filename or executable (for example
// `deps/integ-<hash>` → `deps/integ-<hash>.d`; `deps/liba-<hash>.rlib` → `deps/a-<hash>.d`; `deps/foo.exe` → `deps/foo.d`).
func depInfoCandidates(artifactPath string) []string {
	if artifactPath == "" {
		return nil
	}
	dir := filepath.Dir(artifactPath)
	base := filepath.Base(artifactPath)
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	add(artifactPath + ".d")
	ext := filepath.Ext(base)
	if ext != "" && ext != ".d" {
		stem := strings.TrimSuffix(base, ext)
		add(filepath.Join(dir, stem+".d"))
		if strings.HasPrefix(stem, "lib") && len(stem) > 3 {
			add(filepath.Join(dir, strings.TrimPrefix(stem, "lib")+".d"))
		}
	}
	return out
}

// ParseDepInfo parses a rustc/Cargo Makefile-style `.d` file and returns the sorted, deduplicated dependency file paths.
// It handles escaped spaces (`\ `), line continuations (`\` at EOL), and Windows drive letters (`C:\...`).
func ParseDepInfo(data []byte) []string {
	// Join backslash-newline continuations first.
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\\\n", " ")
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sep := depColonIndex(line)
		if sep < 0 {
			continue
		}
		rhs := strings.TrimSpace(line[sep+1:])
		if rhs == "" {
			continue
		}
		for _, tok := range splitDepTokens(rhs) {
			if tok == "" || seen[tok] {
				continue
			}
			seen[tok] = true
			out = append(out, tok)
		}
	}
	sort.Strings(out)
	return out
}

// depColonIndex finds the rule separator `:` in a Makefile dep-info line (a `:` followed by whitespace or end of line, skipping
// Windows drive letters like `C:\foo` and escaped `\:` sequences).
func depColonIndex(line string) int {
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) && (line[i+1] == ':' || line[i+1] == ' ') {
			i++
			continue
		}
		if line[i] == ':' {
			if i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
				return i
			}
		}
	}
	return -1
}

// splitDepTokens splits the right-hand side of a `.d` rule on unescaped whitespace, unescaping `\ ` and `\:`.
func splitDepTokens(s string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == ' ' || next == '\t' || next == ':' || next == '#' || next == '$' {
				cur.WriteByte(next)
				i++
				continue
			}
		}
		if c == ' ' || c == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// ParseTestList parses the stdout of `<test-binary> --list --format=terse`. Every non-empty line must be `<name>: test`; any
// benchmark line or unexpected line (such as output from a custom `harness = false` test binary) returns an error so the target
// is never narrowed unsafely.
func ParseTestList(out string) ([]string, error) {
	var names []string
	for _, raw := range strings.Split(out, "\n") {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if strings.HasSuffix(l, ": benchmark") {
			return nil, fmt.Errorf("target lists benchmark items (%s): not narrowed", firstN(l, 120))
		}
		name, ok := strings.CutSuffix(l, ": test")
		if !ok {
			return nil, fmt.Errorf("unexpected --list output (custom test harness?): %q", firstN(l, 120))
		}
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, " \t\r\n\x00") || strings.HasPrefix(name, "-") {
			return nil, fmt.Errorf("invalid test name %q in --list output", firstN(name, 120))
		}
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	return names, nil
}

// TestRunVerdict summarizes what libtest printed when running one test function with `--exact`.
type TestRunVerdict struct {
	Ran     bool
	Passed  bool
	Failed  bool
	Ignored bool
	NoTests bool
}

// ParseTestOutput parses libtest combined output for a single `--exact` test invocation of name.
func ParseTestOutput(out, name string) TestRunVerdict {
	var v TestRunVerdict
	exactPrefix := "test " + name + " "
	for _, raw := range strings.Split(out, "\n") {
		l := strings.TrimSpace(raw)
		if l == "running 0 tests" {
			v.NoTests = true
		}
		if strings.HasPrefix(l, exactPrefix) {
			rest := l[len(exactPrefix):]
			if _, after, ok := strings.Cut(rest, "... "); ok {
				v.Ran = true
				switch {
				case after == "ok":
					v.Passed = true
				case after == "FAILED":
					v.Failed = true
				case after == "ignored" || strings.HasPrefix(after, "ignored,") || strings.HasPrefix(after, "ignored "):
					v.Ignored = true
				}
			}
		}
	}
	return v
}

type llvmCovExport struct {
	Type    string `json:"type"`
	Version string `json:"version"`
	Data    []struct {
		Files []struct {
			Filename string  `json:"filename"`
			Segments [][]any `json:"segments"`
		} `json:"files"`
	} `json:"data"`
}

// ParseLLVMCovJSON parses the JSON output of `llvm-cov export --format=text --summary-only=false` into per-filename LineSets
// (executed vs instrumentable-not-executed lines).
func ParseLLVMCovJSON(data []byte) (map[string]LineSet, error) {
	var exp llvmCovExport
	if err := json.Unmarshal(data, &exp); err != nil {
		return nil, fmt.Errorf("malformed llvm-cov JSON: %w", err)
	}
	if exp.Type != "" && exp.Type != "llvm.coverage.json.export" {
		return nil, fmt.Errorf("unexpected llvm-cov export type %q", exp.Type)
	}
	if len(exp.Data) == 0 {
		return nil, fmt.Errorf("llvm-cov JSON has no data entries")
	}
	out := map[string]LineSet{}
	for _, d := range exp.Data {
		for _, f := range d.Files {
			if f.Filename == "" {
				continue
			}
			ls, err := segmentsToLineSet(f.Segments)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.Filename, err)
			}
			if len(ls) == 0 {
				continue
			}
			if cur, ok := out[f.Filename]; ok {
				out[f.Filename] = cur.Union(ls)
			} else {
				out[f.Filename] = ls
			}
		}
	}
	return out, nil
}

type covSeg struct {
	line, col int
	count     int64
	hasCount  bool
	isGap     bool
}

func parseCovSeg(raw []any) (covSeg, error) {
	if len(raw) < 5 {
		return covSeg{}, fmt.Errorf("segment has %d elements (want >= 5)", len(raw))
	}
	line, ok1 := jsonInt(raw[0])
	col, ok2 := jsonInt(raw[1])
	count, ok3 := jsonInt64(raw[2])
	hasCount, ok4 := jsonBool(raw[3])
	if !ok1 || !ok2 || !ok3 || !ok4 || line <= 0 || col <= 0 || count < 0 {
		return covSeg{}, fmt.Errorf("invalid segment values %v", raw)
	}
	isGap := false
	if len(raw) >= 6 {
		var ok bool
		if isGap, ok = jsonBool(raw[5]); !ok {
			return covSeg{}, fmt.Errorf("invalid isGapRegion value %v", raw[5])
		}
	}
	return covSeg{line: line, col: col, count: count, hasCount: hasCount, isGap: isGap}, nil
}

func jsonInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

func jsonInt64(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f != float64(int64(f)) {
		return 0, false
	}
	return int64(f), true
}

func jsonBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		if x == 0 {
			return false, true
		}
		if x == 1 {
			return true, true
		}
	}
	return false, false
}

// segmentsToLineSet converts LLVM coverage segments `[line, col, count, hasCount, isRegionEntry, isGapRegion]` into a LineSet.
// Each non-gap segment i with hasCount=true covers from (line_i, col_i) up to (line_{i+1}, col_{i+1}) (excluding line_{i+1}
// when col_{i+1} == 1).
func segmentsToLineSet(rawSegs [][]any) (LineSet, error) {
	if len(rawSegs) == 0 {
		return nil, nil
	}
	segs := make([]covSeg, len(rawSegs))
	for i, r := range rawSegs {
		s, err := parseCovSeg(r)
		if err != nil {
			return nil, err
		}
		segs[i] = s
	}
	ls := LineSet{}
	for i, s := range segs {
		if !s.hasCount || s.isGap {
			continue
		}
		exec := s.count > 0
		endLine := s.line
		if i+1 < len(segs) {
			next := segs[i+1]
			if next.line < s.line {
				return nil, fmt.Errorf("unsorted segments: line %d after %d", next.line, s.line)
			}
			if next.line == s.line {
				endLine = s.line
			} else if next.col > 1 {
				endLine = next.line
			} else {
				endLine = next.line - 1
			}
		}
		if endLine-s.line > 1_000_000 {
			return nil, fmt.Errorf("segment span %d-%d exceeds limit", s.line, endLine)
		}
		for l := s.line; l <= endLine; l++ {
			ls[l] = ls[l] || exec
		}
	}
	return ls, nil
}
