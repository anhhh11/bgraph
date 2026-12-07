package selector

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"

	"github.com/qxbao/bgraph/internal/eco"
)

// maxAnalyzeWorkers caps the analysis worker count (0 = GOMAXPROCS, at least 2). Tests set it to check that the result
// does not depend on how many jobs run at once.
var maxAnalyzeWorkers = 0

func analyzeWorkers(jobs int) int {
	n := maxAnalyzeWorkers
	if n <= 0 {
		n = max(2, runtime.GOMAXPROCS(0))
	}
	return max(1, min(jobs, n))
}

// analyzeAll analyzes the base and the head tree with every ecosystem, in parallel, and returns the same outcome as the
// sequential order would: job key k = 2*eco index (+1 for head), and when jobs fail the error returned is the one of
// the smallest failing key (failKey), whatever finished first.
//
// That stays deterministic while failing fast: when key k fails, jobs with a larger key are not started and running
// ones are cancelled (their result can no longer be reported), but jobs with a smaller key run to completion, since one
// of them may fail too and would then be the error to report. A panic in an analyzer is that job's error.
// On return, if failErr is nil every result is set (unless ctx was cancelled, which the caller checks).
func analyzeAll(ctx context.Context, in Input) (base, head []*eco.Analysis, failKey int, failErr error) {
	n := len(in.Ecos)
	base = make([]*eco.Analysis, n)
	head = make([]*eco.Analysis, n)
	if n == 0 || ctx.Err() != nil {
		return base, head, -1, nil
	}
	total := 2 * n
	errs := make([]error, total)

	var mu sync.Mutex
	minFail := total // smallest failing key so far; total = none
	running := map[int]context.CancelFunc{}
	// start registers job k as running, or reports that it must be skipped (a smaller key already failed).
	start := func(k int) (context.Context, bool) {
		mu.Lock()
		defer mu.Unlock()
		if k > minFail {
			return nil, false
		}
		jctx, cancel := context.WithCancel(ctx)
		running[k] = cancel
		return jctx, true
	}
	finish := func(k int, err error) {
		mu.Lock()
		defer mu.Unlock()
		if cancel := running[k]; cancel != nil {
			cancel()
			delete(running, k)
		}
		if err == nil || k >= minFail {
			return
		}
		minFail = k
		for rk, cancel := range running {
			if rk > k {
				cancel()
			}
		}
	}
	runJob := func(jctx context.Context, k int) (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
			}
		}()
		e := in.Ecos[k/2]
		if k%2 == 1 {
			a, err := e.Analyze(jctx, in.HeadTree, in.Scanner)
			head[k/2] = a
			return err
		}
		a, err := e.Analyze(jctx, in.BaseTree, in.Scanner)
		base[k/2] = a
		return err
	}

	ch := make(chan int, total)
	for k := range total {
		ch <- k
	}
	close(ch)
	var wg sync.WaitGroup
	for range analyzeWorkers(total) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range ch {
				if ctx.Err() != nil {
					return
				}
				jctx, ok := start(k)
				if !ok {
					continue
				}
				err := runJob(jctx, k)
				errs[k] = err
				finish(k, err)
			}
		}()
	}
	wg.Wait()
	if minFail < total {
		return base, head, minFail, errs[minFail]
	}
	return base, head, -1, nil
}
