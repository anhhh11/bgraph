#!/usr/bin/env bash
# Mill smoke check: static selection of Mill modules through `moduleDeps`, and the printed `./mill <mod>.test ...` command
# run with the real toolchain through the repository's own launcher. Needs java, curl, jq and bgraph ($BGRAPH) on PATH;
# MILL_VERSION picks the launcher (default: the sample's .mill-version).
set -euo pipefail
ECO=${ECO:-mill}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

SAMPLE=$VERIFY_DIR/samples/mill.txtar
group "mill: base repository"
new_repo
version=${MILL_VERSION:-$(tr -d '[:space:]' <"$REPO/.mill-version")}
echo "$version" >"$REPO/.mill-version"
curl -fsSL --retry 3 -o "$REPO/mill" \
	"https://repo1.maven.org/maven2/com/lihaoyi/mill-dist/$version/mill-dist-$version-mill.sh"
chmod +x "$REPO/mill"
(cd "$REPO" && ./mill --version)
TOOLCHAIN="mill $version; $(java -version 2>&1 | head -n 1)"
commit_base
endgroup
scenario s1
fault f1

finish
