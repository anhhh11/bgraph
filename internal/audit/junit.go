package audit

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"slices"
	"strings"
)

type xmlProblem struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type xmlCase struct {
	Name      string       `xml:"name,attr"`
	Classname string       `xml:"classname,attr"`
	Class     string       `xml:"class,attr"`
	File      string       `xml:"file,attr"`
	Failures  []xmlProblem `xml:"failure"`
	Errors    []xmlProblem `xml:"error"`
}

// xmlSuite decodes both <testsuites> and <testsuite> roots (a <testsuites> has only nested suites).
type xmlSuite struct {
	XMLName  xml.Name     `xml:""`
	Name     string       `xml:"name,attr"`
	File     string       `xml:"file,attr"`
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
	var caseMsgs []string // messages of failed cases, to skip a suite-level problem a case already carries
	for _, c := range s.Cases {
		r.Total++
		probs := append(append([]xmlProblem(nil), c.Failures...), c.Errors...)
		if len(probs) == 0 {
			continue // passed or skipped
		}
		msg := probs[0].Message
		if msg == "" {
			msg = probs[0].Text
		}
		caseMsgs = append(caseMsgs, msg)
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
		r.Failures = append(r.Failures, Failure{
			Test:       name,
			Message:    clip(msg),
			Candidates: nonEmpty(c.File, s.File, c.Classname, s.Name),
			Classname:  cls,
			Suite:      s.Name,
			Case:       c.Name,
		})
	}
	// A failure reported on <testsuite> itself (@BeforeAll / @AfterAll / static init crash), whether or not the suite has
	// failed cases or nested suites. Skipped only when a failed case of this suite carries the same message (reporters
	// that copy a case failure up to its suite).
	if probs := append(append([]xmlProblem(nil), s.Failures...), s.Errors...); len(probs) > 0 {
		msg := probs[0].Message
		if msg == "" {
			msg = probs[0].Text
		}
		if !slices.Contains(caseMsgs, msg) {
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
