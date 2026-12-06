package runner

import (
	"slices"

	"github.com/qxbao/bgraph/internal/eco/elixir"
	"github.com/qxbao/bgraph/internal/model"
)

// elixirCommands turns selected Elixir ExUnit test units into `mix test` commands, grouped by Mix project directory
// (run inside each project directory, e.g. `.` or `apps/core`, with paths relative to it):
//   - conventional file units: `mix test <rel files...>`, split into batches when exceeding MaxArgChars;
//   - whole-project units (opaque mix.exs) or files outside the project directory: whole-project `mix test`.
func elixirCommands(tests []model.SelectedTest, opt Options) ([]Command, []string) {
	type group struct {
		whole bool
		files []string
	}
	groups := map[string]*group{}
	var dirs []string
	for _, t := range tests {
		dir := cleanProject(t.Project)
		g := groups[dir]
		if g == nil {
			g = &group{}
			groups[dir] = g
			dirs = append(dirs, dir)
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
	slices.Sort(dirs)
	var cmds []Command
	var notes []string
	prefix := []string{"mix", "test"}
	for _, dir := range dirs {
		g := groups[dir]
		if g.whole || len(g.files) == 0 {
			cmds = append(cmds, Command{
				Runner:  elixir.RunnerMix,
				Project: dir,
				Argv:    slices.Clone(prefix),
				Note:    "the test file set is not known file by file (or a file lies outside the project): running the whole Mix project",
			})
			continue
		}
		paths := dedupe(g.files)
		c, n := batch(elixir.RunnerMix, dir, prefix, paths, maxArgs(opt))
		cmds = append(cmds, c...)
		notes = append(notes, n...)
	}
	return cmds, notes
}
