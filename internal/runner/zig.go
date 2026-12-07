package runner

import (
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/zig"
	"github.com/qxbao/bgraph/internal/model"
)

// zigCommands turns selected Zig units into runnable commands, grouped by project directory and runner setup:
//   - opaque project units (`zig:<dir>::all`) or build-wired units on the default `test` step emit one `zig build test`;
//   - build-wired units with a dedicated named step emit `zig build <step>`;
//   - standalone test root units (`zig-test`) emit `zig test <rel-file>` (skipped when `zig build test` already covers the project's build tests).
func zigCommands(tests []model.SelectedTest, opt Options) []Command {
	type grpKey struct{ dir, setup string }
	type group struct {
		whole      bool
		buildTest  bool
		buildSteps map[string]bool
		testFiles  []string
		rArgs      []string
		rEnv       []string
	}
	groups := map[grpKey]*group{}
	var keys []grpKey
	for _, t := range tests {
		dir := cleanProject(t.Project)
		k := grpKey{dir, setupKey(t)}
		g := groups[k]
		if g == nil {
			g = &group{buildSteps: map[string]bool{}, rArgs: t.RunnerArgs, rEnv: t.RunnerEnv}
			groups[k] = g
			keys = append(keys, k)
		}
		unitDir, target, ok := zig.ParseUnitID(t.Unit)
		if t.Whole || !ok || unitDir != dir || target == "" {
			g.whole = true
			continue
		}
		switch t.Runner {
		case zig.RunnerZigBuild:
			step := t.Package
			if step == "" || step == "test" {
				g.buildTest = true
			} else {
				g.buildSteps[step] = true
			}
		case zig.RunnerZigTest:
			file := target
			if t.Package != "" {
				file = t.Package
			}
			g.testFiles = append(g.testFiles, file)
		default:
			g.whole = true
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
	for _, k := range keys {
		g := groups[k]
		env := mergeEnv(g.rEnv)
		if g.whole {
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigBuild,
				Project: k.dir,
				Argv:    append([]string{"zig", "build", "test"}, g.rArgs...),
				Env:     slices.Clone(env),
				Note:    "build.zig test targets could not be determined statically: running the whole project test step",
			})
			continue
		}
		if g.buildTest {
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigBuild,
				Project: k.dir,
				Argv:    append([]string{"zig", "build", "test"}, g.rArgs...),
				Env:     slices.Clone(env),
			})
		}
		if len(g.buildSteps) > 0 {
			steps := make([]string, 0, len(g.buildSteps))
			for s := range g.buildSteps {
				steps = append(steps, s)
			}
			slices.Sort(steps)
			for _, s := range steps {
				cmds = append(cmds, Command{
					Runner:  zig.RunnerZigBuild,
					Project: k.dir,
					Argv:    append([]string{"zig", "build", s}, g.rArgs...),
					Env:     slices.Clone(env),
				})
			}
		}
		preDash, postDash := splitAtToken(g.rArgs, "--")
		for _, f := range dedupeOrder(g.testFiles, opt.failFast()) {
			argv := append(append(append([]string{"zig", "test"}, preDash...), f), postDash...)
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigTest,
				Project: k.dir,
				Argv:    argv,
				Env:     slices.Clone(env),
			})
		}
	}
	return cmds
}
