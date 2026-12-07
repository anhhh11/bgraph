#!/usr/bin/env bash
# Rust smoke check of the static selection and of the dynamic layer (docs/dynamic-layer.md §13): `bgraph record --eco rust`
# with LLVM source-based coverage must produce complete, usable records; a body-only change must narrow the test functions
# that never execute it and keep the ones that do; the printed `cargo test` commands (including `-- --exact` filters and
# `--no-run`) must pass, and a fault in the changed function must fail them. Needs cargo with llvm-tools-preview, jq and
# bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-rust}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="$(rustc --version) on $(rustc -vV | sed -n 's/^host: //p')"

SAMPLE=$VERIFY_DIR/samples/rust.txtar
group "rust: base repository"
new_repo
(cd "$REPO" && cargo generate-lockfile --offline)
commit_base
endgroup

scenario s1 --dynamic=false
record_dyn rust
scenario d1 --dynamic
fault f1 --dynamic

finish
