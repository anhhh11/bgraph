package runner

import (
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/elixir"
	"github.com/qxbao/bgraph/internal/model"
)

// elixirCommands turns selected Elixir ExUnit test units into `mix test` commands, grouped by Mix project directory and runner setup
// (run inside each project directory, e.g. `.` or `apps/core`, with paths relative to it):
//   - conventional file units: `mix test <rel files...>`, split into batches when exceeding MaxArgChars;
//   - whole-project units (opaque mix.exs) or files outside the project directory: whole-project `mix test`.
func elixirCommands(tests []model.SelectedTest, opt Options) ([]Command, []string) {
	type grpKey struct{ dir, setup string }
	type group struct {
		whole bool
		files []string
		rArgs []string
		rEnv  []string
	}
	groups := map[grpKey]*group{}
	var keys []grpKey
	for _, t := range tests {
		dir := cleanProject(t.Project)
		k := grpKey{dir, setupKey(t)}
		g := groups[k]
		if g == nil {
			g = &group{rArgs: t.RunnerArgs, rEnv: t.RunnerEnv}
			groups[k] = g
			keys = append(keys, k)
		}
		if t.Whole || elixir.IsWholeUnitID(t.Unit) {
			g.whole = true
			continue
		}
		files := t.Files
		if len(files) == 0 {
			files = []string{t.Unit}
		}
		for _, f := range files {
			rel, ok := relTo(dir, f)
			if !ok {
				g.whole = true
				continue
			}
			g.files = append(g.files, rel)
		}
	}
	if !opt.failFast() {
		slices.SortFunc(keys, func(a, b grpKey) int {
			if a.dir != b.dir {
				return strings.Compare(a.dir, b.dir)
			}
			return strings.Compare(a.setup, b.setup)
		})
	}
	var cmds []Command
	var notes []string
	for _, k := range keys {
		g := groups[k]
		preDash, postDash := splitAtToken(g.rArgs, "--")
		prefix := append([]string{"mix", "test"}, preDash...)
		if g.whole || len(g.files) == 0 {
			cmds = append(cmds, Command{
				Runner:  elixir.RunnerMix,
				Project: k.dir,
				Argv:    append(slices.Clone(prefix), postDash...),
				Env:     slices.Clone(mergeEnv(g.rEnv)),
				Note:    "the test file set is not known file by file (or a file lies outside the project): running the whole Mix project",
			})
			continue
		}
		paths := dedupeOrder(g.files, opt.failFast())
		c, n := batchWith(elixir.RunnerMix, k.dir, prefix, paths, postDash, g.rEnv, maxArgs(opt))
		cmds = append(cmds, c...)
		notes = append(notes, n...)
	}
	return cmds, notes
}
