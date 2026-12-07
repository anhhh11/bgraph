#!/usr/bin/env bash
# sbt smoke check: static selection of sbt subprojects through `dependsOn`, and the printed `sbt <sub>/test ...` command
# run with the real toolchain. Needs java, sbt, jq and bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-sbt}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="$(java -version 2>&1 | head -n 1); sbt launcher $(sbt --script-version 2>/dev/null || echo '?')"

SAMPLE=$VERIFY_DIR/samples/sbt.txtar
group "sbt: base repository"
new_repo
commit_base
warm_up "sbt" sbt -batch update Test/compile || true
endgroup
scenario s1
scenario s2
fault f1

finish
