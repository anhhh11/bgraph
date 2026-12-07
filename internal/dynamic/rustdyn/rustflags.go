package rustdyn

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// The recording must build the test binaries with the rustflags the project's own `cargo test` uses, plus
// `-C instrument-coverage`: a `--cfg` or `-C` flag from configuration can change which code a test runs. Cargo takes its
// rustflags from the first of these sources that is set, and ignores the others
// (https://doc.rust-lang.org/cargo/reference/config.html#buildrustflags):
//
//  1. CARGO_ENCODED_RUSTFLAGS (set but empty: no flags);
//  2. RUSTFLAGS (set but empty: no flags);
//  3. every target.<triple>.rustflags and target.<cfg>.rustflags entry that matches the target, joined;
//  4. build.rustflags.
//
// 3 and 4 come from the configuration: the .cargo/config.toml (or .cargo/config) files of the build directory and its
// ancestors and of CARGO_HOME, the CARGO_TARGET_<TRIPLE>_RUSTFLAGS and CARGO_BUILD_RUSTFLAGS variables, and `--config`
// arguments. Arrays of several sources are joined, lower precedence first (CARGO_HOME, then from the outermost directory
// to the build directory, then the environment, then `--config`).
//
// coverageEnv computes those flags, appends `-C instrument-coverage` and passes the result as CARGO_ENCODED_RUSTFLAGS (the
// source Cargo reads first). When the flags cannot be determined exactly it returns why instead, and the recording refuses.

// rustflagsSource is one configured rustflags value.
type rustflagsSource struct {
	where string   // for messages
	flags []string // the value, split
	str   bool     // given as a whitespace-separated string (file values only; merging those is ambiguous)
}

// coverageEnv returns env (the environment of cargo) with CARGO_ENCODED_RUSTFLAGS set to the effective rustflags of a
// `cargo test` run in dir with buildArgs plus `-C instrument-coverage`, and RUSTFLAGS removed. host is the host triple
// (rustc -vV), the target when buildArgs, CARGO_BUILD_TARGET and build.target do not name one. It returns why (non-empty)
// when the effective flags cannot be determined.
func coverageEnv(env []string, dir string, buildArgs []string, host string) ([]string, string) {
	flags, why := effectiveRustflags(env, dir, buildArgs, host)
	if why != "" {
		return nil, why
	}
	var out []string
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if envKeyIs(k, "CARGO_ENCODED_RUSTFLAGS") || envKeyIs(k, "RUSTFLAGS") || envKeyIs(k, "LLVM_PROFILE_FILE") {
			continue
		}
		out = append(out, kv)
	}
	flags = append(flags, "-C", "instrument-coverage")
	return append(out, "CARGO_ENCODED_RUSTFLAGS="+strings.Join(flags, "\x1f")), ""
}

func envKeyIs(k, name string) bool {
	return k == name || runtime.GOOS == "windows" && strings.EqualFold(k, name)
}

// envValue is the last value of name in env (later entries override earlier ones, as exec does).
func envValue(env []string, name string) (string, bool) {
	v, ok := "", false
	for _, kv := range env {
		if k, val, found := strings.Cut(kv, "="); found && envKeyIs(k, name) {
			v, ok = val, true
		}
	}
	return v, ok
}

// effectiveRustflags returns the rustflags Cargo would use (without instrument-coverage), or why they cannot be determined.
func effectiveRustflags(env []string, dir string, buildArgs []string, host string) ([]string, string) {
	if v, ok := envValue(env, "CARGO_ENCODED_RUSTFLAGS"); ok {
		if v == "" {
			return nil, ""
		}
		return strings.Split(v, "\x1f"), ""
	}
	if v, ok := envValue(env, "RUSTFLAGS"); ok {
		return strings.Fields(v), ""
	}

	files, why := cargoConfigFiles(env, dir)
	if why != "" {
		return nil, why
	}
	cliConfigs, why := cliConfigTables(buildArgs)
	if why != "" {
		return nil, why
	}
	tables := append(files, cliConfigs...) // lowest precedence first

	triple, why := cargoBuildTriple(env, buildArgs, tables, host)
	if why != "" {
		return nil, why
	}

	var build, target []rustflagsSource
	cfgTarget := ""
	for _, t := range tables {
		if b, ok := t.data["build"].(map[string]any); ok {
			if v, ok := b["rustflags"]; ok {
				s, err := toSource(t.where+" build.rustflags", v)
				if err != nil {
					return nil, err.Error()
				}
				build = append(build, s)
			}
		}
		if tt, ok := t.data["target"].(map[string]any); ok {
			for key, sub := range tt {
				m, ok := sub.(map[string]any)
				if !ok {
					continue
				}
				v, ok := m["rustflags"]
				if !ok {
					continue
				}
				if strings.HasPrefix(key, "cfg(") {
					cfgTarget = t.where + " target." + key + ".rustflags"
					continue
				}
				if key != triple {
					continue // another target's flags: not used for this build
				}
				s, err := toSource(t.where+" target."+key+".rustflags", v)
				if err != nil {
					return nil, err.Error()
				}
				target = append(target, s)
			}
		}
	}
	// The environment overrides the files and is overridden by --config: insert it before the --config tables' sources.
	envTargetKey := "CARGO_TARGET_" + strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToUpper(triple)) + "_RUSTFLAGS"
	if v, ok := envValue(env, envTargetKey); ok {
		target = insertEnvSource(target, rustflagsSource{where: envTargetKey, flags: strings.Fields(v)})
	}
	if v, ok := envValue(env, "CARGO_BUILD_RUSTFLAGS"); ok {
		build = insertEnvSource(build, rustflagsSource{where: "CARGO_BUILD_RUSTFLAGS", flags: strings.Fields(v)})
	}
	if cfgTarget != "" {
		// Whether a target.<cfg> entry matches needs the target's cfg values; it would join the target flags, and any
		// matching target entry also makes Cargo ignore build.rustflags.
		return nil, cfgTarget + " is set: bgraph cannot tell whether it applies, so it cannot build the recording with the project's rustflags"
	}
	srcs := build
	if len(target) > 0 {
		srcs = target
	}
	return joinSources(srcs)
}

// insertEnvSource inserts s (an environment variable) after the configuration files' sources and before the `--config`
// ones, which is where the environment sits in Cargo's precedence.
func insertEnvSource(srcs []rustflagsSource, s rustflagsSource) []rustflagsSource {
	i := slices.IndexFunc(srcs, func(r rustflagsSource) bool { return strings.HasPrefix(r.where, "--config ") })
	if i < 0 {
		i = len(srcs)
	}
	return slices.Insert(srcs, i, s)
}

// joinSources joins array values in order. A whitespace-separated string value is only accepted alone: how Cargo merges a
// string with other values is not something bgraph reproduces.
func joinSources(srcs []rustflagsSource) ([]string, string) {
	var out []string
	for _, s := range srcs {
		if s.str && len(srcs) > 1 {
			return nil, s.where + " is a string while other configuration also sets rustflags: bgraph cannot tell how Cargo merges them"
		}
		out = append(out, s.flags...)
	}
	return out, ""
}

func toSource(where string, v any) (rustflagsSource, error) {
	switch x := v.(type) {
	case string:
		return rustflagsSource{where: where, flags: strings.Fields(x), str: true}, nil
	case []any:
		s := rustflagsSource{where: where}
		for _, e := range x {
			str, ok := e.(string)
			if !ok {
				return s, fmt.Errorf("%s: unexpected element %v", where, e)
			}
			s.flags = append(s.flags, str)
		}
		return s, nil
	}
	return rustflagsSource{}, fmt.Errorf("%s: unexpected value %v", where, v)
}

// configTable is one parsed configuration source.
type configTable struct {
	where string
	data  map[string]any
}

// cargoConfigFiles returns the configuration files Cargo reads for a build in dir, lowest precedence first: CARGO_HOME's,
// then those of dir's ancestors from the outermost one to dir. A directory with both `config` and `config.toml` uses
// `config`, as Cargo does.
func cargoConfigFiles(env []string, dir string) ([]configTable, string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, "cargo configuration: " + err.Error()
	}
	var dirs []string
	for d := abs; ; d = filepath.Dir(d) {
		dirs = append(dirs, filepath.Join(d, ".cargo"))
		if filepath.Dir(d) == d {
			break
		}
	}
	home, ok := envValue(env, "CARGO_HOME")
	if !ok || home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, "cargo configuration: cannot locate CARGO_HOME: " + err.Error()
		}
		home = filepath.Join(h, ".cargo")
	}
	var out []configTable
	seen := map[string]bool{}
	read := func(d string) string {
		for _, name := range []string{"config", "config.toml"} {
			p := filepath.Join(d, name)
			if seen[p] {
				return ""
			}
			b, err := os.ReadFile(p)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "cargo configuration " + p + ": " + err.Error()
			}
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				continue
			}
			seen[p] = true
			var data map[string]any
			if err := toml.Unmarshal(b, &data); err != nil {
				return "cargo configuration " + p + ": " + err.Error()
			}
			out = append(out, configTable{where: p, data: data})
			return ""
		}
		return ""
	}
	if why := read(home); why != "" {
		return nil, why
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if filepath.Clean(dirs[i]) == filepath.Clean(home) {
			continue // CARGO_HOME inside the tree is read once, with the lowest precedence
		}
		if why := read(dirs[i]); why != "" {
			return nil, why
		}
	}
	return out, ""
}

// cliConfigTables parses the `--config KEY=VALUE` arguments of buildArgs. A `--config` naming a file is refused.
func cliConfigTables(args []string) ([]configTable, string) {
	var out []configTable
	for i := 0; i < len(args); i++ {
		a := args[i]
		var v string
		switch {
		case a == "--config" && i+1 < len(args):
			v = args[i+1]
			i++
		case strings.HasPrefix(a, "--config="):
			v = strings.TrimPrefix(a, "--config=")
		default:
			continue
		}
		if !strings.Contains(v, "=") {
			if strings.Contains(v, "rustflags") || strings.HasSuffix(v, ".toml") {
				return nil, "--config " + v + " names a file: bgraph cannot read its rustflags"
			}
			continue
		}
		var data map[string]any
		if err := toml.Unmarshal([]byte(v), &data); err != nil {
			return nil, "--config " + v + ": " + err.Error()
		}
		out = append(out, configTable{where: "--config " + v, data: data})
	}
	return out, ""
}

// cargoBuildTriple returns the triple Cargo builds for: --target, else CARGO_BUILD_TARGET, else build.target, else host.
func cargoBuildTriple(env, args []string, tables []configTable, host string) (string, string) {
	for i, a := range args {
		switch {
		case a == "--target" && i+1 < len(args):
			return args[i+1], ""
		case strings.HasPrefix(a, "--target="):
			return strings.TrimPrefix(a, "--target="), ""
		}
	}
	if v, ok := envValue(env, "CARGO_BUILD_TARGET"); ok && v != "" {
		return v, ""
	}
	t := ""
	for _, c := range tables {
		b, ok := c.data["build"].(map[string]any)
		if !ok {
			continue
		}
		switch v := b["target"].(type) {
		case nil:
		case string:
			t = v
		default:
			return "", c.where + " build.target is not a single target: bgraph cannot tell which target's rustflags apply"
		}
	}
	if t != "" {
		return t, ""
	}
	if host == "" {
		return "", "the host target triple is unknown"
	}
	return host, ""
}

// CheckRustflags returns why a recording in dir cannot reproduce the project's rustflags ("" when it can), with extra
// added to the process environment and buildArgs as the build's extra arguments.
func CheckRustflags(dir string, extra, buildArgs []string, host string) string {
	_, why := effectiveRustflags(rustEnv(extra), dir, buildArgs, host)
	if why != "" {
		return "the project's rustflags: " + why
	}
	return ""
}
