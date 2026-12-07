# Zig

bgraph selects Zig tests by test root target (or by whole project when `build.zig` computes its test targets dynamically). It reads `build.zig` and `build.zig.zon` as text and follows `@import`, `@embedFile`, `@cImport`/`@cInclude`, and named module edges without executing `zig build`.

## At a glance

| | |
|---|---|
| Granularity | Zig test root (`addTest` target or standalone test file), or the project when `build.zig` is opaque |
| Unit IDs | `zig:<project-dir>::test:<rel-root>` and `zig:<project-dir>::all` |
| Runners | `zig test` (standalone roots), `zig build test` / `zig build <step>` (build-wired targets and opaque projects) |
| Manifests | `build.zig` and `build.zig.zon` |
| Lockfile | `build.zig.zon` dependency hashes at [L0](../lockfiles.md) |
| Dynamic layer | None |

## Supported layouts

- Zig projects are directories containing `build.zig` and/or `build.zig.zon`, at the repository root or in subdirectories.
- Nested Zig packages are separate projects and can depend on one another via literal `.path = "..."` entries in `build.zig.zon`.
- Subdirectories containing another ecosystem's manifest (`package.json`, `Cargo.toml`, `go.mod`, etc.) and no `.zig` files are ignored by Zig so polyglot changes stay isolated.
- Repositories with no `build.zig` or `build.zig.zon` are not claimed by Zig; stray `.zig` files in such repositories follow the general [file rules](../architecture.md#selection-details).

## Test units

- When `build.zig` declares literal `b.addTest(.{ .root_source_file = ... })` or `b.addTest(.{ .root_module = ... })` targets, each root file produces one unit `zig:<project-dir>::test:<rel-root>` (for example `zig:.::test:src/math_test.zig` or `zig:packages/core::test:src/parser_test.zig`). `.root_module` may be a module variable, an inline `b.createModule(...)`, or an artifact's `exe.root_module` (the `zig init` template). Several `addTest` targets with the same root file are one unit that runs every step they are wired to. A root outside the project directory keeps a path relative to the project (`../shared/t.zig`).
- When a Zig project has no `addTest` declarations and no `test` build step in `build.zig`, bgraph discovers `.zig` files containing `test` blocks as standalone `zig-test` units. If one of them (or a file it imports) uses a named module or a C import, which `zig test <file>` cannot provide, the project is opaque.
- When `build.zig` computes test targets dynamically (a path other than a literal, `b.path("...")` or `.{ .path = "..." }`), delegates test setup to an imported helper, wires a test step to something other than a statically resolved `addTest` (an executable's run, `addSystemCommand`...), or fails lexical analysis, the project falls back to one opaque unit `zig:<project-dir>::all`.

## What a unit depends on

- Relative `@import("./foo.zig")` and transitive imports across `.zig` files (including shared files imported outside the project directory).
- Named modules declared in `build.zig` (`b.addModule`, `b.createModule`, `addImport`, `.imports`, and local `b.dependency(...).module(...)` wired through `build.zig.zon` `.path`), plus `"root"` and `"build_options"`.
- Files embedded with `@embedFile("...")` (relative paths and `build.zig` `addAnonymousImport`).
- Local C headers referenced by `@cImport({ @cInclude("..."); })`, resolved relative to the file, project root, `addIncludePath(...)` directories, and header suffix matches within the project.
- `build.zig`, `build.zig.zon`, helper `.zig` files imported by `build.zig`, and declared C source files, its own and those of its local path dependencies.
- `@import("root")` links to the test root. In a file no test reaches it links to the project's manifests rather than guessing `src/root.zig` or `src/main.zig`. `@import("x.zon")` is a file import.

## Changes to manifests, configuration and lockfiles

| Change | Effect |
|---|---|
| Comments or whitespace only in `build.zig` or `build.zig.zon` | No widening |
| Semantic change in `build.zig` | `module`, `manifest_changed` (`Eco: zig`, exact project + local consumers) |
| Semantic change in `build.zig.zon` | `module`, `manifest_changed` (`Eco: zig`, exact project + local consumers) |
| Change to an opaque `build.zig` or `build.zig.zon` | `module`, `config_is_code` (`Eco: zig`, exact project + local consumers) |
| Unreferenced `.zig` file outside every Zig project (when the repo has Zig projects) | `full`, `unreferenced_file` |

## Unresolved and uncertain imports

- Non-literal `@import(expr)` reports `dynamic_import` scoped to the project's `.zig` files (`**/*.zig`), so unrelated non-Zig files in polyglot repositories do not trigger it.
- Non-literal `@embedFile(expr)` reports `dynamic_import` scoped to the project directory.
- Missing relative `.zig` files or unknown named modules not declared in `build.zig` / `build.zig.zon` report `unknown_import` scoped to `**/*.zig` in the project. A file no test reaches does not report unknown named modules: its modules are bound by an artifact bgraph does not run.
- A `build.zig.zon` `.path` dependency that is missing from the tree reports `unknown_import` scoped to that directory. One outside the repository is treated like a url/hash dependency (only a `build.zig.zon` change reaches it).
- Non-standard C headers missing from the project or non-block `@cImport(expr)` report `unknown_import` / `dynamic_import` scoped to header extensions in the project.
- Lexical errors (unterminated strings/chars, unbalanced brackets, binary files, oversized files) report `uncertain_scan` scoped to the project.

## Running the selection

`bgraph command` emits commands per selected Zig project directory:

- Standalone test roots without `build.zig` module/C-lib/option wiring run directly with `zig test <rel-file>`.
- Test targets wired to a dedicated named step (for example `b.step("test-core", ...)`) run `zig build test-core`.
- Targets wired to the default `test` step or opaque `::all` projects run `zig build test` (deduplicated per project).
- `[runner_args]` (`zig-build`, `zig-test`, or `"zig-build@<dir>"`) go after the step or the file; `[runner_env]` goes into the command environment.

```sh
# scope: graph
zig test src/math_test.zig
```

```sh
# scope: graph
zig build test-core
```

## Addressing units in bgraph.toml

In a [`[[rule]]`](../configuration.md#rule), use a project directory, a test root's directory, or an exact unit ID such as `zig:packages/core::test:src/math_test.zig` (or `zig:packages/core::all` for an opaque project). The unit's graph file is virtual, so a glob over `.zig` files cannot address a Zig unit directly.

## Known gaps and over-selection

- Projects that construct test targets in helper functions, loops, or separate build modules fall back to `zig:<dir>::all` and run `zig build test`.
- Multiple build-wired test targets sharing only the default `test` step deduplicate to one `zig build test` invocation.
- `build.zig.zon` dependency hashes are currently classified at L0 (any semantic edit widens the Zig project and its local consumers).
- A `zig test` root that the default `test` step also runs is not dropped when `zig build test` is selected for the same project, so it may run twice.
- No dynamic layer exists for Zig yet.

## See also

- [Architecture](../architecture.md)
- [Configuration](../configuration.md)
- [Integration roadmap](../roadmap.md)
