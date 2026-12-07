package runner

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/cpp"
	"github.com/qxbao/bgraph/internal/model"
)

// Restrict native filters to portable names. Meson interprets wildcards and
// colons, and CTest uses a different regex engine from Go's.
var nativeTestName = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*$`)

// CMakeBuildRunner labels the build step that precedes a ctest command.
const CMakeBuildRunner = "cmake"

// The default filesystems on Windows and macOS fold case, so two spellings
// of a build directory there are the same directory.
var caseInsensitiveFS = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func cppCommands(tests []model.SelectedTest, opt Options) ([]Command, error) {
	if strings.ContainsAny(opt.BuildDir+opt.BuildConfig, "\x00\r\n") || strings.HasPrefix(opt.BuildConfig, "-") {
		return nil, fmt.Errorf("invalid C/C++ build directory or configuration")
	}
	type projRunner struct{ project, runner string }
	type key struct{ project, runner, setup string }
	type group struct {
		names []string
		whole bool
		rArgs []string
		rEnv  []string
	}
	groups := map[key]*group{}
	targets := map[projRunner]bool{}
	var keys []key
	for _, t := range tests {
		pr := projRunner{cleanProject(t.Project), t.Runner}
		targets[pr] = true
		k := key{pr.project, pr.runner, setupKey(t)}
		g := groups[k]
		if g == nil {
			g = &group{rArgs: t.RunnerArgs, rEnv: t.RunnerEnv}
			groups[k] = g
			keys = append(keys, k)
		}
		system, dir, name, ok := cpp.ParseUnitID(t.Unit)
		systemMatches := k.runner == cpp.CTestRunner && system == cpp.CMake || k.runner == cpp.MesonRunner && system == cpp.Meson
		if t.Whole || !ok || !systemMatches || dir != k.project || !nativeTestName.MatchString(name) {
			g.whole = true
		} else {
			g.names = append(g.names, name)
		}
	}
	slices.SortFunc(keys, func(a, b key) int {
		if a.project != b.project {
			return strings.Compare(a.project, b.project)
		}
		if a.runner != b.runner {
			return strings.Compare(a.runner, b.runner)
		}
		return strings.Compare(a.setup, b.setup)
	})
	if filepath.IsAbs(opt.BuildDir) && len(targets) > 1 {
		return nil, fmt.Errorf("the absolute C/C++ build directory %s cannot serve the %d selected C/C++ projects: use a directory relative to each project", opt.BuildDir, len(targets))
	}
	var commands []Command
	dirs := map[string]projRunner{}
	built := map[string]bool{}
	for _, k := range keys {
		g := groups[k]
		pr := projRunner{k.project, k.runner}
		buildDir := opt.BuildDir
		if buildDir == "" {
			buildDir = "build"
			if targets[projRunner{k.project, cpp.CTestRunner}] && targets[projRunner{k.project, cpp.MesonRunner}] {
				if k.runner == cpp.CTestRunner {
					buildDir = "build-cmake"
				} else {
					buildDir = "build-meson"
				}
			}
		}
		dir := filepath.ToSlash(buildDir)
		if !filepath.IsAbs(buildDir) {
			dir = path.Join(k.project, dir)
		}
		dir = path.Clean(dir)
		if caseInsensitiveFS {
			dir = strings.ToLower(dir)
		}
		if old, exists := dirs[dir]; exists && old != pr {
			return nil, fmt.Errorf("C/C++ test commands for %s (%s) and %s (%s) share a build directory", old.project, old.runner, k.project, k.runner)
		}
		dirs[dir] = pr
		if strings.HasPrefix(buildDir, "-") {
			buildDir = "./" + buildDir
		}
		// Arguments after `--` are for the test executables: ctest (4.4 or later) forwards them from the end of its
		// command line, meson takes them through --test-args.
		preDash, postDash := splitAtToken(g.rArgs, "--")
		cmd := Command{Runner: k.runner, Project: k.project, Env: mergeEnv(g.rEnv)}
		var build []string
		switch k.runner {
		case cpp.CTestRunner:
			build = []string{"cmake", "--build", buildDir}
			cmd.Argv = []string{"ctest", "--test-dir", buildDir, "--output-on-failure", "--no-tests=error"}
			if opt.BuildConfig != "" {
				build = append(build, "--config", opt.BuildConfig)
				cmd.Argv = append(cmd.Argv, "--build-config", opt.BuildConfig)
			}
			cmd.Argv = append(cmd.Argv, preDash...)
		case cpp.MesonRunner:
			// meson test has no `--` pass-through (its positional arguments are test names): arguments for the test
			// executables go through --test-args, which meson splits with shlex.
			cmd.Argv = append([]string{"meson", "test", "-C", buildDir, "--print-errorlogs"}, preDash...)
			if len(postDash) > 1 {
				cmd.Argv = append(cmd.Argv, "--test-args="+posixQuoteJoin(postDash[1:])) // "=": argparse reads a separate "-..." value as an option
			}
			postDash = nil
		}
		wholeArgv := append(slices.Clone(cmd.Argv), postDash...)
		if !cppLineFits(k.project, wholeArgv, maxArgs(opt)) || (build != nil && !cppLineFits(k.project, build, maxArgs(opt))) {
			return nil, fmt.Errorf("C/C++ command for %s exceeds the argument limit", k.project)
		}
		if g.whole {
			cmd.Argv = wholeArgv
			cmd.Note = "a selected test has no portable native filter: running the whole project"
		} else {
			slices.Sort(g.names)
			filter := slices.Compact(g.names)
			if k.runner == cpp.CTestRunner {
				for i, name := range filter {
					filter[i] = regexp.QuoteMeta(name)
				}
				filter = []string{"-R", "^(" + strings.Join(filter, "|") + ")$"}
			}
			args := append(slices.Clone(cmd.Argv), filter...)
			args = append(args, postDash...)
			if cppLineFits(k.project, args, maxArgs(opt)) {
				cmd.Argv = args
			} else {
				cmd.Argv = wholeArgv
				cmd.Note = "the native test filter exceeds the argument limit: running the whole project"
			}
		}
		if build != nil && !built[dir] {
			built[dir] = true
			commands = append(commands, Command{Runner: CMakeBuildRunner, Project: k.project, Argv: build,
				Note: "builds the tests of the next ctest command: stop if it fails"})
		}
		commands = append(commands, cmd)
	}
	return commands, nil
}

func cppLineFits(project string, argv []string, maxChars int) bool {
	// Include a conservative allowance for shell quotes and the leading cd.
	length := len(project) + 11
	for _, arg := range argv {
		length += len(arg) + 3 + 4*strings.Count(arg, "'")
	}
	return length <= maxChars
}
