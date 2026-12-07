#!/usr/bin/env bash
# Zig smoke check: static selection of build-wired (`zig build <step>`) and standalone (`zig test <file>`) test roots, and
# the printed commands run with the real toolchain. Needs zig, jq and bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-zig}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="zig $(zig version)"

SAMPLE=$VERIFY_DIR/samples/zig.txtar
group "zig: base repository"
new_repo
commit_base
endgroup
scenario s1
scenario s2
fault f1

finish
