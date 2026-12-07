#!/usr/bin/env bash
# Dart smoke check of the static selection and of the dynamic layer (docs/dynamic-layer.md §14) for a pure Dart package:
# `bgraph record --eco dart` (VM coverage) must produce complete, usable records; a body-only library change must narrow the
# test file that never executes it and keep the one that does; the printed `dart test` commands must pass, and a fault in
# the changed function must fail them. Needs dart, jq and bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-dart}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="$(dart --version 2>&1)"

SAMPLE=$VERIFY_DIR/samples/dart.txtar
group "dart: base repository"
new_repo
(cd "$REPO" && dart pub get)
commit_base
endgroup

scenario s1 --dynamic=false
record_dyn dart
scenario d1 --dynamic
fault f1 --dynamic

finish
