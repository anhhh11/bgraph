package runner

import (
	"slices"

	"github.com/qxbao/bgraph/internal/eco/zig"
	"github.com/qxbao/bgraph/internal/model"
)

// zigCommands turns selected Zig units into runnable commands, grouped by project directory:
//   - opaque project units (`zig:<dir>::all`) or build-wired units on the default `test` step emit one `zig build test`;
//   - build-wired units with a dedicated named step emit `zig build <step>`;
//   - standalone test root units (`zig-test`) emit `zig test <rel-file>` (skipped when `zig build test` already covers the project's build tests).
func zigCommands(tests []model.SelectedTest, _ Options) []Command {
	type group struct {
		whole      bool
		buildTest  bool
		buildSteps map[string]bool
		testFiles  []string
	}
	groups := map[string]*group{}
	var dirs []string
	for _, t := range tests {
		dir := cleanProject(t.Project)
		g := groups[dir]
		if g == nil {
			g = &group{buildSteps: map[string]bool{}}
			groups[dir] = g
			dirs = append(dirs, dir)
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
	slices.Sort(dirs)
	var cmds []Command
	for _, dir := range dirs {
		g := groups[dir]
		if g.whole {
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigBuild,
				Project: dir,
				Argv:    []string{"zig", "build", "test"},
				Note:    "build.zig test targets could not be determined statically: running the whole project test step",
			})
			continue
		}
		if g.buildTest {
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigBuild,
				Project: dir,
				Argv:    []string{"zig", "build", "test"},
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
					Project: dir,
					Argv:    []string{"zig", "build", s},
				})
			}
		}
		for _, f := range dedupe(g.testFiles) {
			cmds = append(cmds, Command{
				Runner:  zig.RunnerZigTest,
				Project: dir,
				Argv:    []string{"zig", "test", f},
			})
		}
	}
	return cmds
}
