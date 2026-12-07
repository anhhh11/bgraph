#!/usr/bin/env bash
# Flutter smoke check of the static selection and of the dynamic layer (docs/dynamic-layer.md §14) for a Flutter package:
# `bgraph record --eco dart` (`flutter test --coverage`, LCOV) must produce complete, usable records; a body-only library
# change must narrow the test file that never executes it and keep the one that does; the printed `flutter test` commands
# must pass, and a fault in the changed function must fail them. Needs flutter, jq and bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-flutter}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="$(flutter --version 2>&1 | head -n 1)"

SAMPLE=$VERIFY_DIR/samples/flutter.txtar
group "flutter: base repository"
new_repo
(cd "$REPO" && flutter pub get)
commit_base
endgroup

scenario s1 --dynamic=false
record_dyn dart
scenario d1 --dynamic
fault f1 --dynamic

finish
