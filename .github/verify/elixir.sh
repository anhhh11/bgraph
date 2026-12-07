#!/usr/bin/env bash
# Elixir smoke check: static selection of ExUnit test files in a single Mix project and in an umbrella, and the printed
# `mix test <files>` commands run with the real toolchain. Needs elixir, mix, jq and bgraph ($BGRAPH) on PATH.
set -euo pipefail
ECO=${ECO:-elixir}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
TOOLCHAIN="$(elixir --version | tail -n 1)"

for s in elixir elixir-umbrella; do
	SAMPLE=$VERIFY_DIR/samples/$s.txtar
	group "$s: base repository"
	new_repo
	(cd "$REPO" && mix deps.get)
	commit_base
	endgroup
	scenario s1
	fault f1
done

finish
