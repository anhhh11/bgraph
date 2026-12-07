package runner

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/rust"
	"github.com/qxbao/bgraph/internal/model"
)

// cargoNote is attached to every plan that contains cargo commands.
const cargoNote = "cargo: running a subset with -p changes feature unification compared to a full workspace run"

// cargoCommands turns selected Cargo-target units into `cargo test` commands, one per package (plus a separate `--doc` command,
// because cargo cannot combine --doc with other target selectors). Units are addressed by package name (-p) when the unit carries
// it, otherwise by --manifest-path. A unit narrowed by the Rust layer (ClassFilter) gets a command of its own with
// `-- --exact <name>...` (`--no-run` when no function is kept: the target still compiles); when that command line exceeds
// maxArgs(opt) the target runs whole with the others.
func cargoCommands(tests []model.SelectedTest, opt Options) ([]Command, []string) {
	type pkgKey struct{ dir, name, setup string }
	type filteredCmd struct {
		unit string
		cmd  Command
	}
	type group struct {
		flags    []string // "--lib", "--test", "a", ...
		doc      bool
		filtered []filteredCmd
		rArgs    []string
		rEnv     []string
	}
	groups := map[pkgKey]*group{}
	var keys []pkgKey
	var notes []string
	for _, t := range tests {
		dir, kind, name, ok := rust.ParseUnitID(t.Unit)
		if !ok {
			// An ID we cannot interpret: run the whole package rather than drop it.
			dir, kind = cleanProject(t.Project), ""
		}
		k := pkgKey{cleanProject(dir), t.Package, setupKey(t)}
		g := groups[k]
		if g == nil {
			g = &group{rArgs: t.RunnerArgs, rEnv: t.RunnerEnv}
			groups[k] = g
			keys = append(keys, k)
		}
		if t.ClassFilter && ok && (kind == rust.KindLib || kind == rust.KindBin || kind == rust.KindTest) {
			sel := cargoPkgSel(k.dir, k.name)
			tf := cargoTargetFlag(kind, name)
			preDash, postDash := splitAtToken(g.rArgs, "--")
			env := mergeEnv(g.rEnv)
			if len(t.Classes) == 0 {
				argv := append(append([]string{"cargo", "test"}, sel...), tf...)
				argv = append(argv, preDash...)
				argv = append(argv, "--no-run")
				g.filtered = append(g.filtered, filteredCmd{unit: t.Unit, cmd: Command{
					Runner:  "cargo",
					Project: k.dir,
					Argv:    argv,
					Env:     slices.Clone(env),
					Note:    "Rust layer: no test function is affected; the target is still compiled",
				}})
				continue
			}
			argv := append(append([]string{"cargo", "test"}, sel...), tf...)
			argv = append(argv, preDash...)
			argv = append(argv, "--", "--exact")
			argv = append(argv, t.Classes...)
			if len(postDash) > 1 {
				argv = append(argv, postDash[1:]...)
			}
			if len(strings.Join(argv, " ")) <= maxArgs(opt) {
				g.filtered = append(g.filtered, filteredCmd{unit: t.Unit, cmd: Command{
					Runner:  "cargo",
					Project: k.dir,
					Argv:    argv,
					Env:     slices.Clone(env),
					Note:    fmt.Sprintf("Rust layer: %d test functions", len(t.Classes)),
				}})
				continue
			}
			notes = append(notes, fmt.Sprintf("cargo: the %d test functions kept by the Rust layer for %s do not fit on one command line: the whole target runs", len(t.Classes), t.Unit))
		}
		switch kind {
		case rust.KindLib:
			g.flags = append(g.flags, "--lib")
		case rust.KindDoc:
			g.doc = true
		case rust.KindBin:
			g.flags = append(g.flags, "--bin", name)
		case rust.KindTest:
			g.flags = append(g.flags, "--test", name)
		case rust.KindBench:
			g.flags = append(g.flags, "--bench", name)
		case rust.KindExample:
			g.flags = append(g.flags, "--example", name)
		default:
			g.flags = append(g.flags, "--all-targets")
			g.doc = true
		}
	}
	if !opt.failFast() {
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].dir != keys[j].dir {
				return keys[i].dir < keys[j].dir
			}
			if keys[i].name != keys[j].name {
				return keys[i].name < keys[j].name
			}
			return keys[i].setup < keys[j].setup
		})
	}
	var cmds []Command
	for _, k := range keys {
		g := groups[k]
		env := mergeEnv(g.rEnv)
		sel := cargoPkgSel(k.dir, k.name)
		if len(g.flags) > 0 {
			argv := append([]string{"cargo", "test"}, sel...)
			argv = append(argv, dedupeFlags(g.flags)...)
			argv = append(argv, g.rArgs...)
			cmds = append(cmds, Command{Runner: "cargo", Project: k.dir, Argv: argv, Env: slices.Clone(env)})
		}
		if g.doc {
			argv := append([]string{"cargo", "test"}, sel...)
			argv = append(argv, "--doc")
			argv = append(argv, g.rArgs...)
			cmds = append(cmds, Command{Runner: "cargo", Project: k.dir, Argv: argv, Env: env,
				Note: "cargo cannot combine --doc with other target selectors"})
		}
		if !opt.failFast() {
			sort.Slice(g.filtered, func(i, j int) bool { return g.filtered[i].unit < g.filtered[j].unit })
		}
		for _, fc := range g.filtered {
			cmds = append(cmds, fc.cmd)
		}
	}
	return cmds, append(notes, cargoNote)
}

func cargoPkgSel(dir, name string) []string {
	if name == "" {
		return []string{"--manifest-path", manifestPath(dir)}
	}
	return []string{"-p", name}
}

func cargoTargetFlag(kind, name string) []string {
	switch kind {
	case rust.KindLib:
		return []string{"--lib"}
	case rust.KindBin:
		return []string{"--bin", name}
	case rust.KindTest:
		return []string{"--test", name}
	}
	return nil
}

func manifestPath(dir string) string {
	if dir == "." {
		return "Cargo.toml"
	}
	return dir + "/Cargo.toml"
}

// dedupeFlags sorts the target selectors (lib first, then bin/test/bench/example groups by name) and drops duplicates.
func dedupeFlags(flags []string) []string {
	type sel struct{ flag, name string }
	var sels []sel
	for i := 0; i < len(flags); i++ {
		if flags[i] == "--lib" || flags[i] == "--all-targets" {
			sels = append(sels, sel{flags[i], ""})
			continue
		}
		sels = append(sels, sel{flags[i], flags[i+1]})
		i++
	}
	order := map[string]int{"--all-targets": 0, "--lib": 1, "--bin": 2, "--test": 3, "--bench": 4, "--example": 5}
	sort.Slice(sels, func(i, j int) bool {
		if order[sels[i].flag] != order[sels[j].flag] {
			return order[sels[i].flag] < order[sels[j].flag]
		}
		return sels[i].name < sels[j].name
	})
	var out []string
	for i, s := range sels {
		if i > 0 && s == sels[i-1] {
			continue
		}
		out = append(out, s.flag)
		if s.name != "" {
			out = append(out, s.name)
		}
	}
	return out
}
