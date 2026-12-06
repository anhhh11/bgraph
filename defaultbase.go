package bgraph

import (
	"context"
	"errors"
	"time"

	"github.com/qxbao/bgraph/internal/model"
)

// DefaultBase picks the default base for the CLI: the merge-base of HEAD with origin/HEAD, then origin/main, main, master.
// Returns an error if no ref is usable (the caller should pass an empty Base → Select returns full/no_base, or report the error).
func (ix *Index) DefaultBase(ctx context.Context) (string, error) {
	for _, ref := range []string{"origin/HEAD", "origin/main", "main", "master"} {
		if _, err := ix.repo.RevParse(ctx, ref); err != nil {
			continue
		}
		if mb, err := ix.repo.MergeBase(ctx, "HEAD", ref); err == nil {
			return mb, nil
		}
	}
	return "", errors.New("no default base found (origin/HEAD, origin/main, main, master); use --base")
}

// StateDir returns the durable state directory of ix ("" when memory-only without StateDir).
func (ix *Index) StateDir() string { return ix.stateDir }

// Unresolved analyzes the working tree and returns every unresolved import (with its widening scope), in a stable order by ecosystem.
func (ix *Index) Unresolved(ctx context.Context) ([]model.Unresolved, error) {
	_, list, err := ix.UnresolvedAt(ctx, "")
	return list, err
}

// UnresolvedAt analyzes rev ("" for the working tree; otherwise a git revision) and returns the resolved commit OID
// ("" for the working tree) and every unresolved import (with its widening scope), in a stable order by ecosystem.
func (ix *Index) UnresolvedAt(ctx context.Context, rev string) (string, []model.Unresolved, error) {
	st, err := ix.AnalyzeRev(ctx, rev)
	if err != nil {
		return "", nil, err
	}
	if st.Unresolved == nil {
		return st.Rev, []model.Unresolved{}, nil
	}
	return st.Rev, st.Unresolved, nil
}

// AnalysisStats are statistics of a tree analysis.
type AnalysisStats struct {
	Rev        string
	Files      int
	Edges      int
	Units      int
	Unresolved []model.Unresolved
	Elapsed    time.Duration
}

// Analyze runs every ecosystem's analysis on the working tree (Snapshot versus HEAD).
func (ix *Index) Analyze(ctx context.Context) (AnalysisStats, error) {
	return ix.AnalyzeRev(ctx, "")
}

// AnalyzeRev runs every ecosystem's analysis on rev ("" for the working tree, otherwise the commit tree of rev).
func (ix *Index) AnalyzeRev(ctx context.Context, rev string) (AnalysisStats, error) {
	start := time.Now()
	var st AnalysisStats
	if rev != "" {
		oid, err := ix.repo.RevParse(ctx, rev)
		if err != nil {
			return st, err
		}
		st.Rev = oid
		rev = oid
	}
	an, err := ix.analyzeRev(ctx, rev)
	if err != nil {
		return st, err
	}
	st.Files = len(an.Tree.Files())
	for _, a := range an.Analyses {
		st.Edges += len(a.Edges)
		st.Units += len(a.Tests)
		st.Unresolved = append(st.Unresolved, a.Unresolved...)
	}
	st.Elapsed = time.Since(start)
	return st, nil
}
