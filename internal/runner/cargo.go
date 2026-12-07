package runner

import (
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
// it, otherwise by --manifest-path.
func cargoCommands(tests []model.SelectedTest) ([]Command, []string) {
	type pkgKey struct{ dir, name, setup string }
	type group struct {
		flags []string // "--lib", "--test", "a", ...
		doc   bool
		rArgs []string
		rEnv  []string
	}
	groups := map[pkgKey]*group{}
	var keys []pkgKey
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
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dir != keys[j].dir {
			return keys[i].dir < keys[j].dir
		}
		if keys[i].name != keys[j].name {
			return keys[i].name < keys[j].name
		}
		return keys[i].setup < keys[j].setup
	})
	var cmds []Command
	for _, k := range keys {
		g := groups[k]
		env := mergeEnv(g.rEnv)
		sel := []string{"-p", k.name}
		if k.name == "" {
			sel = []string{"--manifest-path", manifestPath(k.dir)}
		}
		if len(g.flags) > 0 {
			argv := append([]string{"cargo", "test"}, sel...)
			argv = append(argv, dedupeFlags(g.flags)...)
			argv = append(argv, g.rArgs...)
			cmds = append(cmds, Command{Runner: "cargo", Project: k.dir, Argv: argv, Env: slices.Clone(env)})
		}
		if g.doc {
			argv := append([]string{"cargo", "test"}, sel...)
			argv = append(argv, "--doc")
			argv = append(argv, cargoDocArgs(g.rArgs)...)
			cmds = append(cmds, Command{Runner: "cargo", Project: k.dir, Argv: argv, Env: env,
				Note: "cargo cannot combine --doc with other target selectors"})
		}
	}
	return cmds, []string{cargoNote}
}

// cargoTargetFlags are cargo's target selectors; cargo rejects them next to --doc ("Can't mix --doc with other target
// selecting options"). The singular ones take an optional target name.
var cargoTargetFlags = map[string]bool{
	"--lib": false, "--bins": false, "--tests": false, "--examples": false, "--benches": false, "--all-targets": false, "--doc": false,
	"--bin": true, "--test": true, "--example": true, "--bench": true,
}

// cargoDocArgs drops target selectors (and their names) from runner_args before `--`, for the `cargo test --doc` command.
func cargoDocArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		name, _, inline := strings.Cut(a, "=")
		named, ok := cargoTargetFlags[name]
		if !ok {
			out = append(out, a)
			continue
		}
		if named && !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return out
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
