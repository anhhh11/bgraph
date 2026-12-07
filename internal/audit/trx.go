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
			NotExecuted         int `xml:"notExecuted,attr"`
			Inconclusive        int `xml:"inconclusive,attr"`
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
	Duration string          `xml:"duration,attr"`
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
		st := firstNonEmpty(d.Storage, d.Method.CodeBase)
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
			def := defs[ur.TestID]
			caseName := firstNonEmpty(ur.TestName, def.method)
			full := caseName
			if def.className != "" && caseName != "" && !strings.HasPrefix(caseName, def.className+".") {
				full = def.className + "." + caseName
			} else if full == "" {
				full = firstNonEmpty(def.className, "(unknown test)")
			}
			outcome := strings.TrimSpace(ur.Outcome)
			if outcome == "Passed" {
				r.Passed = append(r.Passed, PassedCase{
					Test:       full,
					Candidates: nonEmpty(def.className, caseName),
					Classname:  def.className,
					Case:       caseName,
					Storage:    def.storage,
				})
			} else {
				// NotExecuted, Skipped, Inconclusive, Pending, empty, or non-Passed Completed
				r.Skipped = append(r.Skipped, Failure{
					Test:       full,
					Message:    clip(outcome),
					Candidates: nonEmpty(def.className, caseName),
					Classname:  def.className,
					Case:       caseName,
					Storage:    def.storage,
				})
			}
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

	// A crashed or aborted test host can leave 0 failed UnitTestResults while ResultSummary records the abort.
	if len(r.Failures) == 0 {
		if why := trxRunFailure(&run); why != "" {
			r.Failures = append(r.Failures, Failure{
				Test:    "(test run aborted)",
				Message: clip(why),
				Storage: soleStorage,
			})
		}
	}
	// If ResultSummary counters report NotExecuted/Inconclusive tests without individual skipped UnitTestResults, record a skipped entry.
	if c := run.Summary.Counters; (c.NotExecuted > 0 || c.Inconclusive > 0) && len(r.Skipped) == 0 {
		r.Skipped = append(r.Skipped, Failure{
			Test:    "(skipped tests in run summary)",
			Message: fmt.Sprintf("notExecuted=%d inconclusive=%d", c.NotExecuted, c.Inconclusive),
			Storage: soleStorage,
		})
	}
	return r, nil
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
