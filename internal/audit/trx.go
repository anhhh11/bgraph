package audit

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

type trxRun struct {
	XMLName     xml.Name `xml:""`
	Definitions []struct {
		ID      string `xml:"id,attr"`
		Name    string `xml:"name,attr"`
		Storage string `xml:"storage,attr"`
		Method  struct {
			CodeBase  string `xml:"codeBase,attr"`
			ClassName string `xml:"className,attr"`
			Name      string `xml:"name,attr"`
		} `xml:"TestMethod"`
	} `xml:"TestDefinitions>UnitTest"`
	Results []trxUnitResult `xml:"Results>UnitTestResult"`
	Summary struct {
		Outcome  string `xml:"outcome,attr"`
		Counters struct {
			Error               int `xml:"error,attr"`
			Timeout             int `xml:"timeout,attr"`
			Aborted             int `xml:"aborted,attr"`
			Disconnected        int `xml:"disconnected,attr"`
			PassedButRunAborted int `xml:"passedButRunAborted,attr"`
		} `xml:"Counters"`
		RunInfos []struct {
			Outcome string `xml:"outcome,attr"`
			Text    string `xml:"Text"`
		} `xml:"RunInfos>RunInfo"`
	} `xml:"ResultSummary"`
}

type trxUnitResult struct {
	TestID   string          `xml:"testId,attr"`
	TestName string          `xml:"testName,attr"`
	Outcome  string          `xml:"outcome,attr"`
	Output   trxOutput       `xml:"Output"`
	Inner    []trxUnitResult `xml:"InnerResults>UnitTestResult"`
}

type trxOutput struct {
	ErrorInfo struct {
		Message string `xml:"Message"`
	} `xml:"ErrorInfo"`
}

type trxDef struct {
	className string
	method    string
	storage   string
}

// parseTRX parses a Visual Studio / `dotnet test --logger trx` XML report (<TestRun>).
func parseTRX(data []byte) (Result, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var run trxRun
	if err := dec.Decode(&run); err != nil && err != io.EOF {
		return Result{}, fmt.Errorf("trx: %w", err)
	}
	if run.XMLName.Local != "TestRun" {
		return Result{}, fmt.Errorf("trx: unexpected root element <%s> (want <TestRun>)", run.XMLName.Local)
	}
	defs := make(map[string]trxDef, len(run.Definitions))
	var soleStorage string
	storages := map[string]bool{}
	for _, d := range run.Definitions {
		cls := cleanTRXClass(d.Method.ClassName)
		// VSTest writes UnitTest.storage lowercased; TestMethod.codeBase keeps the real case, which matters for
		// repo-relative attribution on case-sensitive file systems.
		st := firstNonEmpty(d.Method.CodeBase, d.Storage)
		if st != "" {
			storages[st] = true
			soleStorage = st
		}
		defs[d.ID] = trxDef{
			className: cls,
			method:    firstNonEmpty(d.Method.Name, d.Name),
			storage:   st,
		}
	}
	if len(storages) != 1 {
		soleStorage = ""
	}

	var r Result
	seen := map[[3]string]bool{}
	var visit func(ur trxUnitResult)
	visit = func(ur trxUnitResult) {
		if len(ur.Inner) > 0 {
			failedChild := false
			for _, in := range ur.Inner {
				if trxFailed(in) {
					failedChild = true
				}
				visit(in)
			}
			if failedChild || !trxFailedOutcome(ur.Outcome) {
				return
			}
		}
		r.Total++
		if !trxFailedOutcome(ur.Outcome) {
			return
		}
		def := defs[ur.TestID]
		caseName := firstNonEmpty(ur.TestName, def.method)
		full := caseName
		if def.className != "" && caseName != "" && !strings.HasPrefix(caseName, def.className+".") {
			full = def.className + "." + caseName
		} else if full == "" {
			full = firstNonEmpty(def.className, "(unknown test)")
		}
		key := [3]string{def.storage, def.className, full}
		if seen[key] {
			return
		}
		seen[key] = true
		r.Failures = append(r.Failures, Failure{
			Test:       full,
			Message:    clip(ur.Output.ErrorInfo.Message),
			Candidates: nonEmpty(def.className, caseName),
			Classname:  def.className,
			Case:       caseName,
			Storage:    def.storage,
		})
	}
	for _, ur := range run.Results {
		visit(ur)
	}

	// A crashed or aborted test host leaves the tests after the crash without a UnitTestResult; ResultSummary records the
	// abort. Report it whether or not other tests failed first: the tests that never ran may include narrowed-out ones.
	// With no per-test failure, any error signal in the summary (error/timeout counters, a failed outcome) is unexplained
	// and must surface. With per-test failures those signals are already accounted for: only a real abort adds one.
	var why string
	if len(r.Failures) == 0 {
		why = trxRunFailure(&run)
	} else {
		why = trxRunAbort(&run)
	}
	if why != "" {
		r.Failures = append(r.Failures, Failure{
			Test:    "(test run aborted)",
			Message: clip(why),
			Storage: soleStorage,
		})
	}
	return r, nil
}

// trxRunAbort describes a test host crash or run abort recorded in ResultSummary, or returns "". Unlike trxRunFailure it
// ignores signals that per-test failures already explain (outcome "Failed", error/timeout counters).
func trxRunAbort(run *trxRun) string {
	c := run.Summary.Counters
	aborted := c.Aborted+c.Disconnected+c.PassedButRunAborted > 0
	for _, ri := range run.Summary.RunInfos {
		t := strings.ToLower(ri.Text)
		if strings.EqualFold(ri.Outcome, "Error") && (strings.Contains(t, "aborted") || strings.Contains(t, "crashed")) {
			return ri.Text
		}
	}
	if aborted {
		return fmt.Sprintf("test host reported %d aborted, %d disconnected", c.Aborted+c.PassedButRunAborted, c.Disconnected)
	}
	switch strings.TrimSpace(run.Summary.Outcome) {
	case "Aborted", "Disconnected":
		return "test run outcome: " + strings.TrimSpace(run.Summary.Outcome)
	}
	return ""
}

// cleanTRXClass strips optional assembly qualification ("Ns.Type, Assembly, Version=...") from TestMethod.className.
func cleanTRXClass(s string) string {
	cls, _, _ := strings.Cut(s, ",")
	return strings.TrimSpace(cls)
}

func trxFailed(ur trxUnitResult) bool {
	if trxFailedOutcome(ur.Outcome) {
		return true
	}
	for _, in := range ur.Inner {
		if trxFailed(in) {
			return true
		}
	}
	return false
}

func trxFailedOutcome(outcome string) bool {
	switch strings.TrimSpace(outcome) {
	case "", "Passed", "NotExecuted", "Inconclusive", "Skipped", "Pending", "Completed":
		return false
	default:
		return true
	}
}

func trxRunFailure(run *trxRun) string {
	c := run.Summary.Counters
	badCounters := c.Error+c.Timeout+c.Aborted+c.Disconnected+c.PassedButRunAborted > 0
	sumOutcome := strings.TrimSpace(run.Summary.Outcome)
	sumFailed := sumOutcome != "" && !strings.EqualFold(sumOutcome, "Completed") && !strings.EqualFold(sumOutcome, "Passed")
	for _, ri := range run.Summary.RunInfos {
		t := strings.ToLower(ri.Text)
		if strings.EqualFold(ri.Outcome, "Error") || ((badCounters || sumFailed) && (strings.Contains(t, "aborted") || strings.Contains(t, "crashed"))) {
			return ri.Text
		}
	}
	if badCounters {
		return fmt.Sprintf("test host reported %d error(s), %d timeout(s), %d aborted, %d disconnected",
			c.Error, c.Timeout, c.Aborted+c.PassedButRunAborted, c.Disconnected)
	}
	switch sumOutcome {
	case "Aborted", "Error", "Failed", "Timeout", "Disconnected":
		return "test run outcome: " + sumOutcome
	}
	return ""
}
