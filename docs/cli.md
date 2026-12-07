# Command-line reference

`bgraph <command> [flags]`. Every command that reads a repository takes `--root DIR` (any directory inside the
repository; default `.`) and `--state-dir DIR` (override the durable cache and dynamic-record directory; default
`$BGRAPH_CACHE_DIR/<repo-hash>` when `BGRAPH_CACHE_DIR` is set, else `<user cache dir>/bgraph/<repo-hash>`). Both must
lie outside the repository: a state directory inside it is an error, as its files would be changes of the working tree.

| Command | Purpose |
|---|---|
| [`affected`](#affected) | the selection: scope, tests, widenings |
| [`command`](#command) | the selection as test-runner commands |
| [`explain`](#explain) | why a test is selected, or where a file leads |
| [`dependents`](#dependents) | files and test units that depend (transitively) on the given files |
| [`unresolved`](#unresolved) | unresolved imports with suggested `bgraph.toml` entries |
| [`index`](#index) | analyze a tree and print counts |
| [`audit`](#audit) | shadow mode: check a full-suite run against the selection |
| [`record`](#record) | record per-test dependencies for the dynamic layer |
| [`dynamic import`, `dynamic status`](#dynamic) | manage dynamic-layer records |
| [`mcp`](#mcp) | MCP server on stdio |
| [`agent install`, `agent uninstall`, `agent hook`](#agent) | guidance for coding agents: instruction-file block, skill, hook |
| [`doctor`](#doctor) | diagnose repository, `bgraph.toml`, cache, ecosystems and dynamic-layer readiness |
| [`update`](#update) | replace the binary with a newer release |
| [`version`](#version), `help` | print the version or the usage |

## Exit codes

| Code | Meaning |
|---|---|
| `0` | success (for `audit`: clean) |
| `1` | tool error (git cannot run, unreadable file, write failure...); for `doctor`: issues found (`ok: false`) |
| `2` | usage error (unknown command or flag, wrong arguments) |
| `3` | `audit` only: a failed test lies outside the selection (with `--strict`, also an unmapped failure) |

An uncertain selection is not an error: it is reported as a widening and the exit code is `0`.

## Base and head

`affected`, `command`, `explain` and `audit` compare a **base** with a **head**:

- `--base REF`: a ref or commit. Default: the merge-base of `HEAD` with the first of `origin/HEAD`, `origin/main`,
  `main`, `master` that exists. When none exists, bgraph warns and the selection is `full` (`no_base`). A base that cannot
  be resolved (for example in a shallow clone) also gives `full` (`no_base`).
- `--head REF` (`affected`, `command`, `explain`, `audit`): the target commit. Default: the working tree, including staged, unstaged and
  untracked (non-ignored) files.

## Dynamic-layer flags

`affected`, `command`, `explain` and `audit` accept:

| Flag | Effect |
|---|---|
| `--dynamic` | enable the [dynamic layer](dynamic-layer.md) for this run (every supported ecosystem) |
| `--dynamic=false` | disable it even if `bgraph.toml` enables it |
| `--python EXE` | interpreter (overrides `[dynamic_layer] python`) |
| `--node EXE` | node executable (overrides `[dynamic_layer] node`) |
| `--ruby EXE` | Ruby executable (overrides `[dynamic_layer] ruby`) |
| `--php EXE` | PHP executable (overrides `[dynamic_layer] php`) |
| `--go EXE` | go command (overrides `[dynamic_layer] go`) |
| `--cargo EXE` | cargo command (overrides `[dynamic_layer] cargo`) |
| `--trust-native-env` | as `[dynamic_layer] trust_native_env = true` |

Without `--dynamic`, `bgraph.toml` decides.

## `affected`

```text
bgraph affected [--root DIR] [--base REF] [--head REF] [--json] [--failed ID,...] [dynamic flags]
```

| Flag | Meaning |
|---|---|
| `--json` | print the [selection as JSON](#json-output) |
| `--failed ID,...` | test unit IDs that failed in the previous run; they are always selected if they still exist. A sub-unit ID `<unit>#<sub>` as listed under `narrowed` (PHP: `<dir>::php#<test file>`, Go: `go:<dir>#<TestName>`, Rust: `<pkgdir>::<kind>[:<name>]#<test_name>`) selects its unit, and the dynamic layer keeps that sub-unit (a test class for JVM and .NET, a test file for PHP, a test function for Go and Rust; a Python, Node or Ruby test file for any `<file>#<test>`) |

Text output lists the scope, the base, the number of changed files, each widening (reason, path, tier, scope, detail
and suggestion), warnings, the selected tests with their first reason, and the units removed by the dynamic layer.

```sh
bgraph affected --base origin/main
bgraph affected --base A --head B --json
```

### JSON output

`affected --json` prints a `Selection`:

| Field | Type | Meaning |
|---|---|---|
| `scope` | string | `none`, `graph`, `package`, `module` or `full` ([tiers](architecture.md#scope-tiers)) |
| `base`, `head` | string | resolved commits (`head` empty for the working tree) |
| `changed` | string[] | changed paths |
| `tests` | object[] | selected test units (below); absent when empty, and always empty for `full` |
| `widening` | object[] | widenings (below) |
| `warnings` | object[] | widenings that do not change the scope (`case_mismatch`, `rule_rejected`, `dynamic_skipped`) |
| `always_run` | string[] | new test files and previously failed units |
| `narrowed` | object[] | widened units removed by the dynamic layer: `unit`, `recorded` (time), `commit`, `reason` |
| `index_stats` | object | counters: `units`, `seeds`, `reached`, `unresolved` (and `narrowed_classes` with the JVM class layer, `narrowed_test_files` with the PHP layer) |

A selected test:

| Field | Meaning |
|---|---|
| `unit` | unit ID (a test file, `crate::target`, `maven:<dir>`, `go:<dir>`...; see the [ecosystem pages](README.md#ecosystems)) |
| `project` | the directory the runner runs from |
| `runner` | `jest`, `vitest`, `mocha`, `ava`, `node-test`, `playwright`, `pytest`, `django`, `cargo`, `maven`, `gradle`, `dotnet`, `go`, `phpunit`, `pest`, `swift`, `ctest`, `meson`, `dart`, `flutter` |
| `files` | the unit's files (a virtual node for build-level units) |
| `reasons` | reason chains, each step joined by ` ; `, e.g. `src/a.test.ts --import-> src/util.ts ; src/util.ts (changed)` |
| `whole` | run the project's whole test suite (the test file set is unknown) |
| `dir` | the directory the unit's tests live in, when the unit is narrower than its project (Go: the package directory) |
| `package`, `config` | ecosystem-specific runner addressing details (for example the Cargo package for `-p`, the Go import path, the pytest config file or Django driver; see the ecosystem pages) |
| `test_modules` | declared SwiftPM test modules used to build the package's `swift test --skip` argument |
| `widened` | selected only because of a widening; only such units can be removed by the dynamic layer |
| `dynamic` | why the dynamic layer kept the unit |
| `class_filter`, `classes` | the JVM or .NET class layer narrowed the unit: only these test classes run (the module is still built); the PHP layer: only these test files (repo-relative) run, none when `classes` is empty |
| `runner_args`, `runner_env` | `[runner_args]` and `[runner_env]` entries resolved for this unit (`<runner>@<project>` overriding `<runner>`) |

A widening:

| Field | Meaning |
|---|---|
| `tier` | the tier it widens to |
| `reason` | a [reason code](architecture.md#widening-reasons) |
| `path` | the file that caused it |
| `scope` | the widened directory (empty for `full`) |
| `detail` | human-readable detail |
| `suggest` | a `bgraph.toml` snippet that could narrow it |
| `eco` | restricts a module/package widening to one ecosystem's units |
| `exact` | the widening covers the units of the `scope` project itself, not those of projects nested below it (a Go module inside another module's directory) |

## `command`

```text
bgraph command [--root DIR] [--base REF] [--head REF] [--failed ID,...] [--full-threshold RATIO]
               [--list-dir DIR] [--build-dir DIR] [--build-config NAME] [--no-runner-args] [--json] [dynamic flags]
```

Turns the selection into runner commands, applying any matching [`[runner_args]` and `[runner_env]`](configuration.md#runner_args-and-runner_env)
entries from `bgraph.toml`. Text output starts with `# scope: <scope>` and `# <note>` lines, then one
shell line per command. A command for a nested project runs in a subshell, so every line starts from the repository
root. Any environment variables appear before the executable.

| Flag | Meaning |
|---|---|
| `--head REF` | target commit (default: the working tree) |
| `--failed ID,...` | test unit IDs that failed in the previous run; always re-selected (same rules as `affected --failed`) |
| `--full-threshold RATIO` | `0..1` (`0` = off): when `selected / total` test units exceeds `RATIO`, turn the plan into `full` |
| `--list-dir DIR` | write list files there (Playwright `--test-list`, pytest `@argfile`, Gradle init scripts for class filters) instead of long argument lists |
| `--build-dir DIR` | configured CTest or Meson build directory, relative to each project or absolute |
| `--build-config NAME` | configuration for CMake multi-config builds, such as `Debug` or `Release` |
| `--no-runner-args` | omit `[runner_args]` and `[runner_env]` from the generated commands |
| `--json` | print the plan as JSON |

JSON plan: `scope`, `commands` (each with `runner`, `project` (working directory), `argv`, `shell` (POSIX shell line to
run from the repository root), optional `env`, `list_file`, `batch` / `batches` when split, `note`) and `notes`.

Rules:

- scope `none`: no command (note "no test is affected: nothing to run");
- scope `full`: no command (note "run the full suite");
- a non-`none` scope without tests, or a test unit whose runner has no adapter: the plan's scope becomes `full`, with no
  command and a note saying to run the full suite;
- a command is never emitted with an empty list; long lists are split into batches (8000 characters per command line);
- a runner that cannot express a list safely (a file name with glob characters for Mocha, AVA or `node --test`) falls
  back to a whole-project command, with a note.

The per-runner command shapes are in the [ecosystem pages](README.md#ecosystems).

```sh
$ bgraph command --base origin/main
# scope: graph
# vitest: the argument is a substring of the path, so a.test.ts also matches aa.test.ts (over-selection, safe)
(cd packages/core && npx vitest run src/a.test.ts src/b.test.ts)
```

## `explain`

```text
bgraph explain [--root DIR] [--base REF] [--head REF] [--failed ID,...] [--json] [dynamic flags] <test|file>
```

For a selected test: every reason chain that selected it. For a file: where it leads. For a unit removed by the dynamic
layer: why it was removed or kept. When the selection scope is `full`, explains that the entire suite runs and lists the
`full`-tier widenings responsible. `--json` prints `{target, scope, base, head, lines, widening, warnings, narrowed}`.

## `dependents`

```text
bgraph dependents [--root DIR] [--rev REF] [--json] <file> [<file> ...]
```

Lists the files that depend (transitively) on the queried files (`--rev REF` analyzes a commit instead of the working
tree), tests first, each with its dependency chain, followed by the reached test units and any unresolved imports whose
scope contains a queried file (they may also depend on it). `--json` prints `{files, missing, dependents, tests, unresolved}`.
Relative paths are taken from the current directory when it is inside the repository (as git does), otherwise from the
repository root.

## `unresolved`

```text
bgraph unresolved [--root DIR] [--rev REF] [--class unknown|dynamic|ambiguous|uncertain_scan] [--json]
```

Lists the unresolved imports of the working tree (or commit `--rev REF`), one per line (`file:line "spec" [class] widens to <tier> <scope>`),
with a detail line and a suggested `bgraph.toml` entry (`[[rule]]`, `[[config]]` for computed runner-config keys, or
`[[dynamic]]` for Python dynamic imports). Stale `[[dynamic]]` declarations are listed too. Ends with `total: N`.
`--json` prints the array of unresolved entries, each including its `suggest` snippet when applicable.

## `index`

```text
bgraph index [--root DIR] [--rev REF] [--json]
```

Analyzes the working tree (or commit `--rev REF`) and prints `files`, `edges`, `test units`, `unresolved` and `elapsed`
(`--json`: `{rev, files, edges, test_units, unresolved, elapsed_ms}`). It also warms the
[caches](architecture.md#index-and-caches). `test_units` counts distinct units and `unresolved` the unresolved imports
(stale `bgraph.toml` declarations are listed by `unresolved` and reported by `doctor` as warnings), the same counts as
`doctor`'s index section.

## `audit`

```text
bgraph audit --results FILE [--results FILE ...] [--format auto|junit|trx|jest-json|playwright-json|go-json]
             [--root DIR] [--base REF] [--head REF] [--failed ID,...] [--json] [--log FILE] [--strict] [dynamic flags]
bgraph audit --summary --log FILE [--json]
```

Shadow mode: CI runs the **full** suite as usual, then `audit` computes the selection for the same change and reports
every failed test that lies outside it. Such a failure is an unsafe miss, a flaky test or a failure that already existed
on the base; the audit cannot tell which, so it reports and a human judges.

| Flag | Meaning |
|---|---|
| `--results FILE` | test results (repeatable): JUnit XML, VSTest TRX (`dotnet test --logger trx`), Jest/Vitest JSON, Playwright JSON, `go test -json` output |
| `--format` | `auto` (default) or a fixed format: `junit`, `trx`, `jest-json`, `playwright-json`, `go-json` |
| `--json` | print the report as JSON: `scope`, `base`, `head`, `selected`, `total` (test units at head), `full` (the selection runs the whole suite), `failed`, `missed[]`, `unmapped[]`, `warnings[]` (optional), `clean` |
| `--log FILE` | append one JSON line per run (the report's fields and `time`) and print the number of clean runs in a row |
| `--strict` | also exit `3` when a failure cannot be mapped to a test file or unit |
| `--summary` | with `--log FILE` and no `--results`: aggregate the log instead of auditing (see below) |

A failed test in `missed[]` or `unmapped[]` has `file` (the test file it was mapped to, when known), `unit` (the test
unit ID for package-, module-, target- or project-level ecosystems), `test`, `source` (the results file) and `reason`.

- Failures are mapped across all 11 ecosystems: file-level test units (Node, Python, Ruby, Dart), Go packages
  (`go-json`), JVM Maven/Gradle modules (Surefire/Gradle JUnit class or file names), .NET projects (VSTest `.trx` and
  JUnit class, file or test assembly paths), PHP Composer/PHPUnit/Pest projects (JUnit `file` or `class`), Rust Cargo
  targets (`cargo nextest` binary IDs, doc-tests, `.rs` files and `#[test]` functions), SwiftPM test targets
  (`swift test --xunit-output`), and C/C++ CTest/Meson registered tests and GoogleTest suites.
- Failures that cannot be attributed to a known test file or unit (for example JUnit from Mocha with describe names
  only, or a failure ambiguous between a selected and an unselected unit) are listed as `unmapped`, never dropped. When
  all failed test cases in a non-full run are `unmapped`, `audit` emits a `warnings` notice so an unverified run is
  visible even without `--strict`.
- `go test -json` (`go-json`, auto-detected when the first line is a test2json event): a failed test maps to the Go
  unit whose import path is the event's `Package` (the unit is the package, `go:<dir>`). Only leaf failures count (a
  parent test fails with its subtest); a package that failed with no failed test (build failure, panic in `init` or
  `TestMain`, timeout) is one failure named `(package failed)`. Lines that are not JSON (build errors when stderr is
  merged) are skipped; with them in the first line, pass `--format go-json`.
- A failure in a unit or sub-unit removed by the dynamic layer — including a Go test function, a JVM or .NET test class,
  or a PHP test file excluded by `class_filter` — is a miss like any other.
- A run whose scope is `full` is trivially clean.

`--summary` reads a log (one line per run, possibly concatenated from several CI artifacts) and prints: runs, clean runs,
clean runs in a row at the end, the runs with missed failures (time, head and the missed tests), unmapped failures, the
runs whose selection was the whole suite, and the selected units against the total: mean and median share of the suite
over the runs that logged a total (a full run counts as 100 %). Lines that are not audit runs are counted and skipped.
With `--json`: `runs`, `skipped_lines`, `clean_runs`, `clean_streak`, `missed_runs[]` (`time`, `base`, `head`, `missed`,
`tests[]`), `unmapped`, `unmapped_runs`, `full_runs`, `full_share`, `measured_runs`, `mean_selected`, `mean_total`,
`mean_share`, `median_share`, `unmeasured_runs` (shares are fractions). Exit code `0`.

Switch selection on after N clean shadow runs in a row. A ready-to-adapt GitHub Actions workflow is in
[`ci/shadow-github-actions.yml`](ci/shadow-github-actions.yml); to audit the dynamic layer with records made on the
default branch, see [`ci/record-github-actions.yml`](ci/record-github-actions.yml).

## `record`

```text
bgraph record [--root DIR] [--eco python|node|jvm|dotnet|ruby|php|go|rust|dart] [--units GLOB] [--jobs N] [--timeout D] [--allow-dirty]
              [--resume] [--out FILE] [--build-args ARGS] [--keep-logs] [--python EXE] [--node EXE] [--ruby EXE] [--php EXE] [--go EXE]
              [--cargo EXE] [--dart EXE] [--flutter EXE] [--trust-native-env] [--json] [--quiet]
```

Runs test units with a dependency collector and stores the records of the [dynamic layer](dynamic-layer.md).

| Flag | Default | Meaning |
|---|---|---|
| `--eco` | `[dynamic_layer] ecosystems`, else every ecosystem with test units (one whose toolchain cannot record is then skipped with a warning) | record one ecosystem |
| `--units GLOB` | all | only units matching the glob (PHP: the project unit `<dir>::php` or its test files `<dir>::php#<file>`; Go: the package `go:<dir>` or its functions `go:<dir>#<Name>`; Rust: the target `<pkgdir>::<kind>[:<name>]` or its functions `<unit>#<name>`) |
| `--jobs N` | Python, Ruby, PHP, Go, Rust and Dart: half the CPUs; Node: a quarter; JVM and .NET: min(4, CPUs/2) parallel test JVMs or test hosts | parallelism |
| `--timeout D` | `10m` | per unit (per build for JVM, per test host for .NET); a unit that times out gets an incomplete record |
| `--allow-dirty` | off | record a working tree that differs from `HEAD` |
| `--resume` | off | Python, Node, Ruby, PHP, Go and Rust: do not run again the units whose stored record (state directory, or `--out FILE`) is still current: same environment and collector, passed, every dependency unchanged (Python, Node, Ruby and PHP: made in a tree with exactly the same file paths, so that no file added since could be picked up; Go: the same `.go` files in each package directory of its build; Rust: the same `.rs` files in each directory a target compiles; PHP records tainted with shared-state writes, or left unchecked by an interruption, are re-run). Incomplete records count: running them again gives the same verdict. PHP projects are still listed; Go packages and Rust targets are still built and listed |
| `--out FILE` | the state directory | write the records to a JSONL file instead (import elsewhere with `bgraph dynamic import`) |
| `--build-args ARGS` | – | JVM: extra Maven/Gradle arguments; .NET: extra `dotnet restore/build/test` arguments (e.g. `-c Release`); Go: extra `go list`/`go test -c` flags; Rust: extra `cargo test --no-run` flags (e.g. `--features ...`); space-separated |
| `--keep-logs` | off | JVM: keep the collector logs |
| `--json` | off | print the summary as JSON |
| `--quiet` | off | no per-unit progress |

Ruby (`--eco ruby`) runs each test file as the runner adapter does, with the collector preloaded through `RUBYOPT` and the
`--ruby` executable's directory first on `PATH`; the environment variables of the shell (`BUNDLE_GEMFILE`, `BUNDLE_PATH`,
`BUNDLE_WITHOUT`...) apply, see [dynamic layer §10.4](dynamic-layer.md#104-collector).

PHP (`--eco php`) lists the test files of each Composer project with a PHPUnit XML configuration, then runs each test file
alone as the runner adapter does, with the collector prepended through an ini file on `PHP_INI_SCAN_DIR` and Xdebug in
`coverage,develop` mode; the `--php` executable must load Xdebug 3 and have no `auto_prepend_file`, see
[dynamic layer §11.4](dynamic-layer.md#114-collector).

Go (`--eco go`) builds one coverage-instrumented test binary per package and runs each top-level test function alone,
from the package directory, with `GOCOVERDIR` set; `GOFLAGS` applies to the build (set build tags there: records made
with `--build-args` are not used at selection time), see [dynamic layer §12.4](dynamic-layer.md#124-collector).

Rust (`--eco rust`) builds one LLVM coverage-instrumented test binary (`-C instrument-coverage`) per narrowable Cargo
target (`lib`, `bin`, `test`) into a temporary `--target-dir` and runs each test function alone with `LLVM_PROFILE_FILE`,
merging profiles with `llvm-profdata` and exporting line coverage with `llvm-cov` (`rustup component add llvm-tools-preview`),
see [dynamic layer §13.4](dynamic-layer.md#134-collector).

Dart / Flutter (`--eco dart`) runs each narrowable test file alone with `dart test --coverage` (VM JSON) or
`flutter test --coverage` (LCOV) and `--reporter json`, auditing recorded repository dependencies for untraceable runtime I/O
(`dart:io`, `dart:ffi`, `dart:isolate`, `dart:mirrors`, Flutter asset/golden APIs), see
[dynamic layer §14.4](dynamic-layer.md#144-collector).

The summary lists the commit, units, recorded, complete (and passed), incomplete, failed, the store, elapsed time, the native
toolchain addons accepted (Node), the units reused by `--resume` and the incomplete reasons. Exit code `0` even when some
units failed or are incomplete.

Interrupted (Ctrl+C, SIGTERM, SIGHUP or SIGQUIT, or a cancelled context through the library's `Index.Record`), the recording
kills the unit processes and stores the records it made before exiting with code `1`: those of the ecosystems and units
that finished (and, for Go and Rust, finished packages' and targets' function lists), not of the ones the interruption killed. `--resume` then
runs only what is left.

In GitHub Actions, the `qxbao/bgraph` action runs it with `mode: record` (the `records` input is the `--out` file; `args`
go to `bgraph record`), and its other modes import a `records` file before running. See
[`ci/record-github-actions.yml`](ci/record-github-actions.yml): record nightly on the default branch into the Actions
cache, restore the newest records on pull requests.

## `dynamic`

```text
bgraph dynamic import [--root DIR] FILE
bgraph dynamic status [--root DIR] [--eco python|node|jvm|dotnet|ruby|php|go|rust|dart] [--python EXE] [--node EXE] [--ruby EXE] [--php EXE] [--go EXE] [--cargo EXE] [--dart EXE] [--flutter EXE] [--trust-native-env] [--json]
```

- `import` merges a records file (from `record --out`) into the store, for example records made by CI on the main branch.
- `status` reports, per ecosystem, the store, whether `[dynamic_layer]` enables it, the number of records and recorded
  units, records of the current environment, records usable at `HEAD` (and why the others are not) and the incomplete
  reasons. Without `--eco` it reports Python, Node, JVM, .NET, Ruby, PHP, Go, Rust and Dart when they have records, test units or
  are enabled in `bgraph.toml`; with `--json`, an object for `--eco`, else an array.

## `mcp`

```text
bgraph mcp [--root DIR] [--state-dir DIR] [--python EXE] [--node EXE] [--ruby EXE] [--php EXE] [--go EXE] [--trust-native-env]
```

Runs a [Model Context Protocol](https://modelcontextprotocol.io) server on stdio, with one index per session so repeated
queries are fast. `--state-dir` points the server at another durable cache and dynamic-record directory (for example the
one CI records into); `--python`, `--node`, `--ruby`, `--php`, `--go` and `--trust-native-env` override `bgraph.toml`
`[dynamic_layer]` as for `affected`. Tools:

| Tool | Arguments | Result |
|---|---|---|
| `affected_tests` | `base?`, `head?`, `previously_failed?`, `exclude?`, `limit?`, `dynamic?`, `compact?` | the selection: scope, tests with reasons, widening, warnings, narrowed units |
| `test_commands` | `base?`, `head?`, `previously_failed?`, `exclude?`, `list_dir?`, `full_threshold?`, `build_dir?`, `build_config?`, `limit?`, `dynamic?` | the `command` plan: scope, each command with its `shell` line (run from the repository root), notes, widening, warnings; commands are never truncated, and scope `full` has none |
| `dependents_of` | `files`, `rev?`, `limit?`, `compact?` | the files that depend on the given files (tests first), each with its dependency chain, the selected test units, and the unresolved imports that may depend on them |
| `explain_selection` | `target`, `base?`, `head?`, `previously_failed?`, `exclude?`, `limit?`, `dynamic?` | why a test is selected, or where a file leads |
| `unresolved_imports` | `rev?`, `class?`, `path_prefix?`, `limit?` | unresolved imports with their widening scope, counts by class and a `bgraph.toml` suggestion each |
| `repo_status` | `eco?` | HEAD, default base, `bgraph.toml` health, graph statistics, detected ecosystems and runners, cache warnings, dynamic record stores |

Results are size-bounded (`limit`, default 200, max 5000): when a list is cut, `truncated` is true and the `*_total`
counts give the real size. The `widening`, `warnings`, `narrowed` and `unresolved` sections are always present;
`scope: full` means run the whole suite. `compact: true` sets the per-test `files`/`reasons` and per-dependent `chain`
to null (`runner_paths` and `test_modules` are kept).

Every tool only reads, except `test_commands` with `list_dir`: it writes runner list files there. A relative `list_dir`
is placed under the state directory (`<state-dir>/lists/`), never in the working tree, and a directory inside the
repository is refused: list files there would be changes of the next selection. `test_commands` is therefore announced
as not read-only (but not destructive).

```json
{
  "mcpServers": {
    "bgraph": { "command": "bgraph", "args": ["mcp", "--root", "/path/to/repo"] }
  }
}
```

With Claude Code: `claude mcp add bgraph -- bgraph mcp --root /path/to/repo`.

The server instructions tell the agent when to call which tool. Tool errors (a bad argument, an unknown ref for
`dependents_of`) are tool results with `isError` set, not protocol errors. The same tools are a Go API: see
[Coding agents](agents.md#go-api).

## `agent`

```text
bgraph agent install   [--root DIR] [--target auto|claude|agents|claude,agents] [--skill] [--hook] [--mcp] [--json]
bgraph agent uninstall [--root DIR] [--json]
bgraph agent hook
```

`install` writes the guidance that makes coding agents use bgraph to the repository root (details in
[Coding agents](agents.md)):

| Flag | Meaning |
|---|---|
| `--target` | `claude` (`CLAUDE.md`), `agents` (`AGENTS.md`), both, or `auto` (default: the existing ones, both when neither exists) |
| `--skill` | also write the `bgraph-test` skill (`.claude/skills`, `.agents/skills`, per target) |
| `--hook` | also add the PostToolUse hook: `.claude/settings.local.json` (target `claude`), `.codex/hooks.json` (target `agents`; Codex asks the user to approve it with `/hooks`) |
| `--mcp` | also add the bgraph server to `.mcp.json` |
| `--json` | print the changes as JSON: `[{"path", "action", "note"}]`, action `created`, `updated`, `removed`, `unchanged` or `skipped` |

The instruction-file block is delimited by `<!-- bgraph:start -->` / `<!-- bgraph:end -->`; a second `install` changes
nothing. `uninstall` removes the block, the generated skills, the hook entry and the default `.mcp.json` entry, deletes
the files and directories that end up empty, and leaves everything else alone.

`hook` is the hook command of Claude Code and Codex: it reads the hook input on stdin and, after a Bash call that ran a whole test
suite, prints a context note pointing at `bgraph command`, once per session. It always exits `0`.

## `update`

`bgraph update [--check] [--version VERSION] [--force]` replaces the running binary with the latest release (or
`--version`, which may also downgrade). It downloads the archive for the current OS and CPU from GitHub releases,
verifies it against the release's `checksums.txt` (SHA-256), and swaps the binary in place; a binary that is already
current is left alone.

| Flag | Meaning |
|---|---|
| `--check` | only print whether a newer release exists |
| `--version VERSION` | install that release, e.g. `0.2.0` |
| `--force` | install even when the version is the same, or the binary is a development build (`dev` or a Go pseudo-version) |

The binary's directory must be writable (rerun with `sudo` if bgraph was installed into a system directory). On Windows
the old binary is renamed to `bgraph.exe.old`, because a running executable cannot be overwritten; the next `update`
removes it. A binary managed by a package manager is better updated through that package manager.

## `doctor`

```text
bgraph doctor [--root DIR] [--python EXE] [--node EXE] [--ruby EXE] [--php EXE] [--go EXE] [--trust-native-env] [--json]
```

Inspects the repository and local setup without modifying project files:

- **git**: `HEAD` (including unborn repositories), shallow-clone detection, and `DefaultBase` resolution;
- **config**: `bgraph.toml` presence (`tracked`, `local`, or absent), strict TOML validation, and semantic rule checks
  (`[[rule]]` `affects` targets that match no test unit, `affects = "none"` rules matching graph nodes, stale
  `[[dynamic]]`, `[[config]]`, and `[[generated]]` declarations);
- **cache**: durable state directory, `scan.sqlite` presence and byte size, and store warnings;
- **index & ecosystems**: file, edge, test-unit, and unresolved-import counts across detected ecosystems and runners;
- **dynamic layer**: interpreter/SDK probe readiness, collector requirements (JDK `javac`/`jar` for JVM, Xdebug 3 for
  PHP), and `DynamicStatus` counts across all seven dynamic ecosystems (`python`, `node`, `jvm`, `dotnet`, `ruby`,
  `php`, `go`).

`--json` prints the structured `DoctorReport` (`ok`, `root`, `git`, `config`, `cache`, `index`, `ecosystems`, `dynamic`,
`issues`, `warnings`). In `dynamic`, `test_units` counts the working tree's units (as `index` does) and
`head_test_units` those at `HEAD`, the commit record status is computed against.

Exit code `0` when no issue is found (warnings alone do not fail), `1` when the report lists issues (`ok: false`) or doctor
cannot run.

## `version`

`bgraph version` (or `bgraph --version`) prints `bgraph <version>`. Release binaries carry the release version (for
example `bgraph 0.1.0`); a binary built with `go install github.com/qxbao/bgraph/cmd/bgraph@<version>` reports the module
version; other source builds report the version Go stamps from the checkout, or `dev`. The MCP server announces the
same version.
