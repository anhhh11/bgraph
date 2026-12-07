#!/usr/bin/env bash
# Put the bgraph binary cross-compiled by the build job (downloaded to $RUNNER_TEMP/bgraph-dist) on PATH for later steps.
set -euo pipefail
case "$RUNNER_OS-$RUNNER_ARCH" in
Linux-X64) f=bgraph-linux-amd64 exe=bgraph ;;
macOS-ARM64) f=bgraph-darwin-arm64 exe=bgraph ;;
macOS-X64) f=bgraph-darwin-amd64 exe=bgraph ;;
Windows-X64) f=bgraph-windows-amd64.exe exe=bgraph.exe ;;
*)
	echo "::error::no bgraph build for $RUNNER_OS-$RUNNER_ARCH"
	exit 1
	;;
esac
bin=$RUNNER_TEMP/bgraph-bin
mkdir -p "$bin"
cp "$RUNNER_TEMP/bgraph-dist/$f" "$bin/$exe"
chmod +x "$bin/$exe"
echo "$bin" >>"$GITHUB_PATH"
"$bin/$exe" version
