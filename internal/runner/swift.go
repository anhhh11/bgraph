package runner

import (
	"regexp"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/swift"
	"github.com/qxbao/bgraph/internal/model"
)

var swiftModuleName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func swiftCommands(tests []model.SelectedTest, opt Options) []Command {
	type pkgKey struct{ dir, setup string }
	type suite struct {
		modules  []string
		selected map[string]bool
		whole    bool
		rArgs    []string
		rEnv     []string
	}
	packages := map[pkgKey]*suite{}
	var keys []pkgKey
	for _, test := range tests {
		dir := cleanProject(test.Project)
		k := pkgKey{dir, setupKey(test)}
		if packages[k] == nil {
			packages[k] = &suite{modules: test.TestModules, selected: map[string]bool{}, rArgs: test.RunnerArgs, rEnv: test.RunnerEnv}
			keys = append(keys, k)
		}
		group := packages[k]
		unitDir, target, ok := swift.ParseUnitID(test.Unit)
		if test.Whole || !ok || unitDir != dir || target == "" || !slices.Contains(group.modules, target) || !slices.Equal(group.modules, test.TestModules) {
			group.whole = true
			continue
		}
		group.selected[target] = true
	}
	slices.SortFunc(keys, func(a, b pkgKey) int {
		if a.dir != b.dir {
			return strings.Compare(a.dir, b.dir)
		}
		return strings.Compare(a.setup, b.setup)
	})
	cmds := make([]Command, 0, len(keys))
	for _, k := range keys {
		group := packages[k]
		base := append([]string{"swift", "test"}, group.rArgs...)
		cmd := Command{Runner: swift.Runner, Project: k.dir, Argv: base, Env: mergeEnv(group.rEnv)}
		if group.whole {
			cmd.Note = "test modules could not be determined for this package: running the whole package"
		} else {
			var excluded []string
			for _, module := range group.modules {
				if !group.selected[module] && swiftModuleName.MatchString(module) {
					excluded = append(excluded, module)
				}
			}
			if len(excluded) > 0 {
				// Keep tests discovered in linked libraries and XCTest cases with
				// unqualified Objective-C names. Skip only known module prefixes.
				slices.Sort(excluded)
				pattern := `^(?:` + strings.Join(slices.Compact(excluded), "|") + `)\.`
				argv := append([]string{"swift", "test", "--skip", pattern}, group.rArgs...)
				if len(strings.Join(argv, " "))+2 <= maxArgs(opt) {
					cmd.Argv = argv
				} else {
					cmd.Note = "the Swift test skip pattern exceeds the argument limit: running the whole package"
				}
			}
		}
		cmds = append(cmds, cmd)
	}
	return cmds
}
