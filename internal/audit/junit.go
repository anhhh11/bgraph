package audit

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

type xmlProblem struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type xmlCase struct {
	Name          string       `xml:"name,attr"`
	Classname     string       `xml:"classname,attr"`
	Class         string       `xml:"class,attr"`
	File          string       `xml:"file,attr"`
	Time          string       `xml:"time,attr"`
	Skipped       []struct{}   `xml:"skipped"`
	Failures      []xmlProblem `xml:"failure"`
	Errors        []xmlProblem `xml:"error"`
	FlakyFailures []xmlProblem `xml:"flakyFailure"`
	RerunFailures []xmlProblem `xml:"rerunFailure"`
	FlakyErrors   []xmlProblem `xml:"flakyError"`
	RerunErrors   []xmlProblem `xml:"rerunError"`
}

// xmlSuite decodes both <testsuites> and <testsuite> roots (a <testsuites> has only nested suites).
type xmlSuite struct {
	XMLName  xml.Name     `xml:""`
	Name     string       `xml:"name,attr"`
	File     string       `xml:"file,attr"`
	Time     string       `xml:"time,attr"`
	Suites   []xmlSuite   `xml:"testsuite"`
	Cases    []xmlCase    `xml:"testcase"`
	Failures []xmlProblem `xml:"failure"`
	Errors   []xmlProblem `xml:"error"`
}

func parseJUnit(data []byte) (Result, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root xmlSuite
	if err := dec.Decode(&root); err != nil && err != io.EOF {
		return Result{}, fmt.Errorf("junit: %w", err)
	}
	if root.XMLName.Local != "testsuite" && root.XMLName.Local != "testsuites" {
		return Result{}, fmt.Errorf("junit: unexpected root element <%s> (want <testsuite> or <testsuites>)", root.XMLName.Local)
	}
	var r Result
	walkSuite(root, &r)
	return r, nil
}

func walkSuite(s xmlSuite, r *Result) {
	failedCases := 0
	for _, c := range s.Cases {
		r.Total++
		dur := parseSeconds(c.Time)
		// In Surefire and cargo-nextest JUnit XSD, <flakyFailure>/<flakyError> means failed-then-passed on retry, whereas
		// <failure>+<rerunFailure> (or <error>+<rerunError>) means the test failed its initial attempt AND every retry
		// (a deterministic failure, never flaky).
		hasExplicitFlaky := len(c.FlakyFailures)+len(c.FlakyErrors) > 0
		hasRerunTag := len(c.RerunFailures)+len(c.RerunErrors) > 0
		name := c.Name
		if c.Classname != "" && c.Name != "" {
			name = c.Classname + " > " + c.Name
		}
		cls := c.Classname
		if strings.Contains(c.Class, `\`) {
			// PHPUnit writes class="Tests\FooTest" alongside dotted classname="Tests.FooTest".
			cls = c.Class
		} else if cls == "" {
			cls = c.Class
		}
		cands := nonEmpty(c.File, s.File, c.Classname, s.Name)

		probs := append(append([]xmlProblem(nil), c.Failures...), c.Errors...)
		if len(probs) == 0 {
			if hasExplicitFlaky || hasRerunTag {
				r.Cases = append(r.Cases, TestCase{
					Test:        name,
					Outcome:     OutcomeFlaked,
					DurationSec: dur,
					Candidates:  cands,
					Classname:   cls,
					Suite:       s.Name,
					Case:        c.Name,
				})
			} else if len(c.Skipped) == 0 {
				r.Cases = append(r.Cases, TestCase{
					Test:        name,
					Outcome:     OutcomePass,
					DurationSec: dur,
					Candidates:  cands,
					Classname:   cls,
					Suite:       s.Name,
					Case:        c.Name,
				})
			}
			continue // passed (or flaked-then-passed) or skipped
		}
		failedCases++
		msg := probs[0].Message
		if msg == "" {
			msg = probs[0].Text
		}
		outcome := OutcomeFail
		if hasExplicitFlaky {
			outcome = OutcomeFlaked
		}
		r.Cases = append(r.Cases, TestCase{
			Test:        name,
			Outcome:     outcome,
			DurationSec: dur,
			Candidates:  cands,
			Classname:   cls,
			Suite:       s.Name,
			Case:        c.Name,
		})
		r.Failures = append(r.Failures, Failure{
			Test:        name,
			Message:     clip(msg),
			Candidates:  cands,
			Classname:   cls,
			Suite:       s.Name,
			Case:        c.Name,
			Flaky:       hasExplicitFlaky,
			DurationSec: dur,
		})
	}
	// A suite that failed before running any testcase (e.g. @BeforeAll / static init crash reported on <testsuite>).
	if failedCases == 0 && len(s.Suites) == 0 {
		if probs := append(append([]xmlProblem(nil), s.Failures...), s.Errors...); len(probs) > 0 {
			msg := probs[0].Message
			if msg == "" {
				msg = probs[0].Text
			}
			r.Failures = append(r.Failures, Failure{
				Test:       firstNonEmpty(s.Name, "(test suite failed)"),
				Message:    clip(msg),
				Candidates: nonEmpty(s.File, s.Name),
				Classname:  s.Name,
				Suite:      s.Name,
			})
		}
	}
	for _, sub := range s.Suites {
		// A nested suite without its own file attribute inherits the parent's.
		if sub.File == "" {
			sub.File = s.File
		}
		walkSuite(sub, r)
	}
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseSeconds(raw string) float64 {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}
