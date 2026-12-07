package dartdyn

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// vmCoverageDoc is the JSON format written by `dart test --coverage=<dir>` (package:coverage / Dart VM service).
type vmCoverageDoc struct {
	Type     string `json:"type"`
	Coverage []struct {
		Source string `json:"source"`
		Script struct {
			URI string `json:"uri"`
		} `json:"script"`
		Hits []int `json:"hits"`
	} `json:"coverage"`
}

// ParseVMCoverage parses one Dart VM coverage JSON document and merges line hit counts into dst (or returns a new map).
// Every line in hits is recorded: count > 0 means executed, count == 0 means instrumentable but not executed.
func ParseVMCoverage(b []byte, dst map[string]map[int]int) (map[string]map[int]int, error) {
	var doc vmCoverageDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return dst, fmt.Errorf("parse VM coverage JSON: %w", err)
	}
	if doc.Type != "" && doc.Type != "CodeCoverage" {
		return dst, fmt.Errorf("unexpected VM coverage JSON type %q", doc.Type)
	}
	if dst == nil {
		dst = map[string]map[int]int{}
	}
	for _, entry := range doc.Coverage {
		src := entry.Source
		if src == "" {
			src = entry.Script.URI
		}
		if src == "" {
			continue
		}
		if len(entry.Hits)%2 != 0 {
			return dst, fmt.Errorf("malformed VM coverage hits for %q: odd length %d", src, len(entry.Hits))
		}
		lines := dst[src]
		if lines == nil {
			lines = map[int]int{}
			dst[src] = lines
		}
		for i := 0; i+1 < len(entry.Hits); i += 2 {
			ln, cnt := entry.Hits[i], entry.Hits[i+1]
			if ln <= 0 || cnt < 0 {
				return dst, fmt.Errorf("malformed VM coverage hit (%d, %d) for %q", ln, cnt, src)
			}
			lines[ln] += cnt
		}
	}
	return dst, nil
}

// ParseLCOV parses a Flutter LCOV report (`flutter test --coverage --coverage-path=...`) and merges line hit counts per source file.
// Relative SF paths are resolved against baseDir when non-empty.
func ParseLCOV(b []byte, baseDir string) (map[string]map[int]int, error) {
	out := map[string]map[int]int{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	var cur string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "", line == "end_of_record":
			cur = ""
		case strings.HasPrefix(line, "SF:"):
			sf := strings.TrimSpace(strings.TrimPrefix(line, "SF:"))
			if sf == "" {
				cur = ""
				continue
			}
			if baseDir != "" && !filepath.IsAbs(sf) && !strings.HasPrefix(sf, "package:") && !strings.HasPrefix(sf, "file://") {
				sf = filepath.Join(baseDir, filepath.FromSlash(sf))
			}
			cur = sf
			if out[cur] == nil {
				out[cur] = map[int]int{}
			}
		case strings.HasPrefix(line, "DA:"):
			if cur == "" {
				return nil, fmt.Errorf("LCOV DA line before SF: %q", line)
			}
			rest := strings.TrimPrefix(line, "DA:")
			parts := strings.Split(rest, ",")
			if len(parts) < 2 {
				return nil, fmt.Errorf("malformed LCOV DA line: %q", line)
			}
			ln, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			cnt, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err1 != nil || err2 != nil || ln <= 0 || cnt < 0 {
				return nil, fmt.Errorf("malformed LCOV DA values: %q", line)
			}
			out[cur][ln] += cnt
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// SuiteInfo is one test suite reported by `dart test --reporter json` / `flutter test --reporter json`.
type SuiteInfo struct {
	ID       int
	Platform string
	Path     string
}

// ReporterSummary summarizes the JSONL events from `dart test --reporter json` or `flutter test --reporter json`.
type ReporterSummary struct {
	Events         int
	Suites         []SuiteInfo
	NonVMPlatforms []string
	Ran            int // non-hidden, non-skipped testDone events
	Passed         int
	Failed         int
	LoadFailed     bool
	Done           bool
	Success        bool
}

type reporterEvent struct {
	Type    string `json:"type"`
	Success *bool  `json:"success"`
	Suite   *struct {
		ID       int    `json:"id"`
		Platform string `json:"platform"`
		Path     string `json:"path"`
	} `json:"suite"`
	Test *struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"test"`
	TestID  int    `json:"testID"`
	Result  string `json:"result"`
	Skipped bool   `json:"skipped"`
	Hidden  bool   `json:"hidden"`
	Error   string `json:"error"`
}

// ParseReporterJSON parses the JSONL stream emitted by `dart test --reporter json` / `flutter test --reporter json`.
// Non-JSON lines (e.g. compiler notices or stdout prints before the reporter starts) are tolerated while counting valid events.
func ParseReporterJSON(b []byte) ReporterSummary {
	var sum ReporterSummary
	nonVM := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var ev reporterEvent
		if err := json.Unmarshal(raw, &ev); err != nil || ev.Type == "" {
			continue
		}
		sum.Events++
		switch ev.Type {
		case "suite":
			if ev.Suite != nil {
				sum.Suites = append(sum.Suites, SuiteInfo{ID: ev.Suite.ID, Platform: ev.Suite.Platform, Path: ev.Suite.Path})
				p := strings.ToLower(strings.TrimSpace(ev.Suite.Platform))
				if p != "" && p != "vm" {
					nonVM[p] = true
				}
			}
		case "testDone":
			if ev.Hidden {
				if ev.Result != "" && ev.Result != "success" {
					sum.LoadFailed = true
				}
				continue
			}
			if ev.Skipped {
				continue
			}
			sum.Ran++
			if ev.Result == "success" {
				sum.Passed++
			} else {
				sum.Failed++
			}
		case "error":
			sum.LoadFailed = true
		case "done":
			sum.Done = true
			if ev.Success != nil && *ev.Success {
				sum.Success = true
			}
		}
	}
	for p := range nonVM {
		sum.NonVMPlatforms = append(sum.NonVMPlatforms, p)
	}
	slices.Sort(sum.NonVMPlatforms)
	return sum
}

// FormatLineCov formats line hits as "<executed ranges>|<unexecuted instrumentable ranges>" (matching dynamic.Record.LineCov).
func FormatLineCov(hits map[int]int) string {
	var execLines, unexecLines []int
	for ln, cnt := range hits {
		if ln <= 0 {
			continue
		}
		if cnt > 0 {
			execLines = append(execLines, ln)
		} else {
			unexecLines = append(unexecLines, ln)
		}
	}
	return formatRanges(execLines) + "|" + formatRanges(unexecLines)
}

func formatRanges(lines []int) string {
	if len(lines) == 0 {
		return ""
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	var b strings.Builder
	start, prev := lines[0], lines[0]
	flush := func() {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(start))
		if prev > start {
			b.WriteByte('-')
			b.WriteString(strconv.Itoa(prev))
		}
	}
	for _, ln := range lines[1:] {
		if ln == prev+1 {
			prev = ln
			continue
		}
		flush()
		start, prev = ln, ln
	}
	flush()
	return b.String()
}

// ParseLineCov decodes a dynamic.Record.LineCov value into sorted [from, to] ranges of executed and unexecuted instrumentable lines.
func ParseLineCov(s string) (exec, unexec [][2]int, ok bool) {
	a, b, cut := strings.Cut(s, "|")
	if !cut {
		return nil, nil, false
	}
	e, ok1 := parseRanges(a)
	u, ok2 := parseRanges(b)
	if !ok1 || !ok2 {
		return nil, nil, false
	}
	return e, u, true
}

func parseRanges(s string) ([][2]int, bool) {
	if s == "" {
		return nil, true
	}
	parts := strings.Split(s, ",")
	out := make([][2]int, 0, len(parts))
	for _, p := range parts {
		x, y, two := strings.Cut(p, "-")
		a, err1 := strconv.Atoi(x)
		if err1 != nil || a <= 0 {
			return nil, false
		}
		b := a
		if two {
			var err2 error
			b, err2 = strconv.Atoi(y)
			if err2 != nil || b < a {
				return nil, false
			}
		}
		out = append(out, [2]int{a, b})
	}
	return out, true
}

// anyLineIn reports whether any range in rs overlaps [from, to].
func anyLineIn(rs [][2]int, from, to int) bool {
	for _, r := range rs {
		if r[0] <= to && r[1] >= from {
			return true
		}
	}
	return false
}

// anyLineAtOrAfter reports whether any range in rs contains a line >= line.
func anyLineAtOrAfter(rs [][2]int, line int) bool {
	for _, r := range rs {
		if r[1] >= line {
			return true
		}
	}
	return false
}
