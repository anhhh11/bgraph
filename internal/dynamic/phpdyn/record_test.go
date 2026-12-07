package phpdyn

import (
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
)

func TestInterruptedTaintAndUnchecked(t *testing.T) {
	t0 := time.Unix(1000, 0)
	outs := []Outcome{
		{Unit: "u#tests/ATest.php"},
		{Unit: "u#tests/BTest.php", OutsideRead: []string{"/var/tmp/shared.cache"}},
	}
	recs := []dynamic.Record{
		{Unit: "u#tests/ATest.php", Complete: true, Pass: true, Recorded: t0},
		{Unit: "u#tests/BTest.php", Complete: true, Pass: true, Recorded: t0},
	}
	recs = InterruptedTaint(outs, recs)
	if !recs[0].Complete {
		t.Errorf("a test file that read nothing outside the repository stays complete: %+v", recs[0])
	}
	if recs[1].Complete || !strings.HasPrefix(recs[1].Incomplete, InterruptedReason) ||
		!strings.Contains(recs[1].Incomplete, "/var/tmp/shared.cache") || !recs[1].Recorded.Equal(t0) {
		t.Errorf("reader: %+v", recs[1])
	}

	t1 := t0.Add(time.Hour)
	r := Unchecked(dynamic.Record{Unit: "u#tests/CTest.php", Complete: false, Incomplete: "x", Pass: true, Recorded: t0}, "kept", t1)
	if r.Complete || r.Incomplete != "x; "+InterruptedReason+"kept" || !r.Recorded.Equal(t1) || !r.Pass {
		t.Errorf("Unchecked: %+v", r)
	}
}
