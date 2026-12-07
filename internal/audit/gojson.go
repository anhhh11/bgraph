package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// goEvent is one line of `go test -json` (cmd/test2json). Build events of Go ≥ 1.24 carry ImportPath instead of Package
// and are ignored: a failed build also ends in a package-level fail event.
type goEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Output  string  `json:"Output"`
	Elapsed float64 `json:"Elapsed"`
}

// parseGoJSON reads `go test -json` output. A failed test maps to its package (Failure.Package): the Go unit is the
// package, never a file. Only leaf failures are reported (a parent test fails whenever a subtest does). A package that
// failed without any failed test (build failure, panic in TestMain or init, timeout, os.Exit) is one failure named
// "(package failed)". Lines that are not JSON (go build errors when stderr is merged into stdout) are skipped; output that
// holds no event at all is an error.
func parseGoJSON(data []byte) (Result, error) {
	var r Result
	var order []goKey
	var passOrder []goKey
	passed := map[goKey]bool{}
	failed := map[goKey]bool{}
	elapsed := map[goKey]float64{}
	msg := map[goKey]string{}
	events := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev goEvent
		if json.Unmarshal(line, &ev) != nil || ev.Action == "" {
			continue
		}
		events++
		if ev.Package == "" {
			continue
		}
		k := goKey{ev.Package, ev.Test}
		switch ev.Action {
		case "output":
			// The message is the test's last output line before its result (t.Fatal's reason, usually).
			if ev.Test != "" && !failed[k] {
				if s := strings.TrimSpace(ev.Output); s != "" && !strings.HasPrefix(s, "=== ") && !strings.HasPrefix(s, "--- ") {
					msg[k] = s
				}
			}
		case "pass":
			if ev.Elapsed > 0 {
				elapsed[k] = ev.Elapsed
			}
			if ev.Test != "" {
				r.Total++
			}
			if !passed[k] {
				passed[k] = true
				passOrder = append(passOrder, k)
			}
		case "skip":
			if ev.Test != "" {
				r.Total++
			}
		case "fail":
			if ev.Elapsed > 0 {
				elapsed[k] = ev.Elapsed
			}
			if ev.Test != "" {
				r.Total++
			}
			if !failed[k] {
				failed[k] = true
				order = append(order, k)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Result{}, fmt.Errorf("go-json: %w", err)
	}
	if events == 0 {
		return Result{}, errors.New("go-json: no test2json event")
	}
	// Leaf failures only; the package-level fail only when none of its tests failed.
	pkgHasTest := map[string]bool{}
	for _, k := range order {
		if k.test != "" {
			pkgHasTest[k.pkg] = true
		}
	}
	pkgDurAssigned := map[string]bool{}
	pkgHasSummary := func(pkg string) bool {
		return passed[goKey{pkg, ""}] || failed[goKey{pkg, ""}]
	}
	caseDurForPkg := func(pkg string, fallback float64) float64 {
		if pkgDurAssigned[pkg] {
			return 0
		}
		if d := elapsed[goKey{pkg, ""}]; d > 0 {
			pkgDurAssigned[pkg] = true
			return d
		}
		if !pkgHasSummary(pkg) {
			return fallback
		}
		return 0
	}
	for _, k := range passOrder {
		// Record package-level pass duration (or top-level test passes when package summary event is absent).
		if k.test == "" {
			r.Cases = append(r.Cases, TestCase{Test: "(package passed)", Outcome: OutcomePass, DurationSec: caseDurForPkg(k.pkg, 0), Package: k.pkg})
		} else if !strings.Contains(k.test, "/") && !pkgHasSummary(k.pkg) {
			r.Cases = append(r.Cases, TestCase{Test: k.test, Outcome: OutcomePass, DurationSec: elapsed[k], Package: k.pkg})
		}
	}
	for _, k := range order {
		if k.test == "" {
			if !pkgHasTest[k.pkg] {
				r.Cases = append(r.Cases, TestCase{Test: "(package failed)", Outcome: OutcomeFail, DurationSec: caseDurForPkg(k.pkg, elapsed[k]), Package: k.pkg})
				r.Failures = append(r.Failures, Failure{Test: "(package failed)", Package: k.pkg, DurationSec: elapsed[k]})
			}
			continue
		}
		if hasFailedChild(failed, k.pkg, k.test) {
			continue
		}
		dur := elapsed[k]
		if dur == 0 {
			dur = elapsed[goKey{k.pkg, ""}]
		}
		r.Cases = append(r.Cases, TestCase{Test: k.test, Outcome: OutcomeFail, DurationSec: caseDurForPkg(k.pkg, dur), Package: k.pkg})
		r.Failures = append(r.Failures, Failure{Test: k.test, Message: clip(msg[k]), Package: k.pkg, DurationSec: dur})
	}
	return r, nil
}

type goKey struct{ pkg, test string }

func hasFailedChild(failed map[goKey]bool, pkg, test string) bool {
	for k := range failed {
		if k.pkg == pkg && strings.HasPrefix(k.test, test+"/") {
			return true
		}
	}
	return false
}

// isGoJSON reports whether the first JSON value of data looks like a test2json event.
func isGoJSON(data []byte) bool {
	line := data
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		line = data[:i]
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil {
		return false
	}
	_, ok := m["Action"]
	return ok
}
