#!/usr/bin/env bash
# Runs bgraph for the composite action (action.yml) and writes the step outputs.
#
# Environment: BGRAPH (binary), MODE (command | affected | audit | record), BASE (optional), ROOT, ARGS (extra flags,
# split with shell-style quotes and newlines), RECORDS (optional records file: written by mode record, imported before
# the other modes), CACHE (optional "true"|"false"), EVENT_NAME, BASE_REF, BEFORE, MERGE_GROUP_BASE.
set -euo pipefail

err() { echo "::error title=bgraph::$*"; exit 1; }
native() {
  if [ "${RUNNER_OS:-}" = "Windows" ] && command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s' "$1"; fi
}
posix() {
  if [ "${RUNNER_OS:-}" = "Windows" ] && command -v cygpath >/dev/null 2>&1; then cygpath -u "$1"; else printf '%s' "$1"; fi
}

# split_args splits $1 into `extra`, without eval, globbing, or expansion:
#   - spaces, tabs and newlines separate arguments;
#   - '...' and "..." group text containing spaces; neither has escapes (put a ' inside "..." and a " inside '...');
#   - a backslash is always literal, so Windows paths pass unchanged: D:\a\_temp\ and "C:\out dir\" included. The one
#     exception: a backslash standing alone at the end of a line (after a space) is a line continuation and is dropped;
#   - a line whose first non-blank character is # is a comment; a # anywhere else is literal (--failed go:pkg#T, #42).
extra=()
split_args() {
  local s="$1" len=${#1} i=0 ch tok="" in_tok=0 quoted=0 quote="" line_start=1
  while [ "$i" -lt "$len" ]; do
    ch="${s:i:1}"
    if [ -n "$quote" ]; then
      if [ "$ch" = "$quote" ]; then
        quote=""
      else
        tok="${tok}${ch}"
      fi
    else
      case "$ch" in
        ' ' | $'\t' | $'\n' | $'\r')
          if [ "$in_tok" -eq 1 ]; then
            # A lone unquoted backslash ending a line continues it: drop it.
            if ! { [ "$quoted" -eq 0 ] && [ "$tok" = "\\" ] && { [ "$ch" = $'\n' ] || [ "$ch" = $'\r' ]; }; }; then
              extra[${#extra[@]}]="$tok"
            fi
            tok=""
            in_tok=0
            quoted=0
          fi
          [ "$ch" = $'\n' ] && line_start=1
          ;;
        "#")
          if [ "$line_start" -eq 1 ]; then
            while [ $((i + 1)) -lt "$len" ] && [ "${s:i+1:1}" != $'\n' ]; do
              i=$((i + 1))
            done
          else
            tok="${tok}#"
            in_tok=1
          fi
          ;;
        "'" | '"')
          quote="$ch"
          in_tok=1
          quoted=1
          line_start=0
          ;;
        *)
          tok="${tok}${ch}"
          in_tok=1
          line_start=0
          ;;
      esac
    fi
    i=$((i + 1))
  done
  if [ -n "$quote" ]; then
    err "unterminated quote ($quote) in args"
  fi
  if [ "$in_tok" -eq 1 ] && ! { [ "$quoted" -eq 0 ] && [ "$tok" = "\\" ]; }; then
    extra[${#extra[@]}]="$tok"
  fi
}

# json_array_lines extracts string lines from indented JSON when jq is unavailable, decoding JSON escapes.
# mode="shell" extracts `      "shell": "..."` values; mode="notes" extracts elements inside `  "notes": [ ... ]`.
json_array_lines() {
  awk -v target="$1" '
    function unescape(s,    out, i, n, c, nx, hx, hi, lo) {
      out = ""
      n = length(s)
      i = 1
      while (i <= n) {
        c = substr(s, i, 1)
        if (c != "\\") {
          out = out c
          i++
          continue
        }
        if (i == n) {
          out = out "\\"
          break
        }
        nx = substr(s, i + 1, 1)
        if (nx == "\"" || nx == "\\" || nx == "/") { out = out nx; i += 2; continue }
        if (nx == "n") { out = out "\n"; i += 2; continue }
        if (nx == "r") { out = out "\r"; i += 2; continue }
        if (nx == "t") { out = out "\t"; i += 2; continue }
        if (nx == "b") { out = out "\b"; i += 2; continue }
        if (nx == "f") { out = out "\f"; i += 2; continue }
        if (nx == "u" && i + 5 <= n) {
          hx = tolower(substr(s, i + 2, 4))
          if (substr(hx, 1, 2) == "00") {
            hi = index("0123456789abcdef", substr(hx, 3, 1)) - 1
            lo = index("0123456789abcdef", substr(hx, 4, 1)) - 1
            if (hi >= 0 && lo >= 0) {
              out = out sprintf("%c", hi * 16 + lo)
              i += 6
              continue
            }
          }
        }
        out = out "\\" nx
        i += 2
      }
      return out
    }
    target == "shell" && /^      "shell": "/ {
      line = $0
      sub(/\r$/, "", line)
      sub(/^      "shell": "/, "", line)
      sub(/",?$/, "", line)
      print unescape(line)
    }
    target == "notes" {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^  "notes": \[/) { in_notes = 1; next }
      if (in_notes && line ~ /^  \]/) { in_notes = 0; next }
      if (in_notes && line ~ /^    "/) {
        sub(/^    "/, "", line)
        sub(/",?$/, "", line)
        print unescape(line)
      }
    }
  ' "$2"
}

bin=$(posix "${BGRAPH:-bgraph}")
mode=${MODE:-command}
root=${ROOT:-.}
case "$mode" in
  command | affected | audit | record) ;;
  *) err "invalid mode: '$mode' (want command, affected, audit or record)" ;;
esac

if [ "$mode" != "record" ] && [ "$(git -C "$root" rev-parse --is-shallow-repository 2>/dev/null || echo false)" = "true" ]; then
  echo "::warning title=bgraph::shallow clone: the base commit may be missing and the selection is then 'full'. Check out with actions/checkout and fetch-depth: 0."
fi

zero=0000000000000000000000000000000000000000
base=${BASE:-}
if [ "$mode" = "record" ]; then
  : # records the checked-out commit: no base
elif [ -z "$base" ]; then
  case "${EVENT_NAME:-}" in
    pull_request | pull_request_target)
      base="origin/${BASE_REF:-}"
      ;;
    merge_group)
      base=${MERGE_GROUP_BASE:-HEAD~1}
      ;;
    *)
      # push: everything since the commit before the push (all of its commits); otherwise, or for a new branch or a
      # rewritten history whose old head is gone, the last commit only.
      if [ -n "${BEFORE:-}" ] && [ "$BEFORE" != "$zero" ] && git -C "$root" cat-file -e "${BEFORE}^{commit}" 2>/dev/null; then
        base=$BEFORE
      else
        base=HEAD~1
      fi
      ;;
  esac
fi
[ "$mode" = "record" ] || echo "bgraph $mode: base $base"

if [ -n "${ARGS:-}" ]; then
  split_args "$ARGS"
fi

tmp="$(posix "${RUNNER_TEMP:-${TMPDIR:-/tmp}}")"
mkdir -p "$tmp"

# Extract any explicit --state-dir from `extra` so `dynamic import` uses the same store, or configure a portable
# workspace cache directory when `cache: true` is enabled.
user_state_dir=""
idx=0
while [ "$idx" -lt "${#extra[@]}" ]; do
  arg="${extra[$idx]}"
  case "$arg" in
    --state-dir=* | -state-dir=*)
      user_state_dir="${arg#*=}"
      ;;
    --state-dir | -state-dir)
      if [ $((idx + 1)) -lt "${#extra[@]}" ]; then
        user_state_dir="${extra[$((idx + 1))]}"
      fi
      ;;
  esac
  idx=$((idx + 1))
done

# abs_posix PATH: PATH in POSIX form, made absolute against the current directory (where bgraph resolves it too).
abs_posix() {
  local p
  p=$(posix "$1")
  case "$p" in
    /*) printf '%s' "$p" ;;
    *) printf '%s/%s' "$(pwd)" "$p" ;;
  esac
}
# under PATH DIR: PATH is DIR or lies inside it (both absolute POSIX paths, compared as text).
under() {
  case "${1%/}/" in
    "${2%/}/"*) return 0 ;;
    *) return 1 ;;
  esac
}
# supports_state_dir: the binary knows --state-dir and BGRAPH_CACHE_DIR (added together; a pinned older release has
# neither and would reject the flag).
supports_state_dir() {
  { "$bin" command -h 2>&1 || true; } | grep -q -- '-state-dir'
}

import_state_flags=()
cmd_state_flags=()
cache_root="$tmp/bgraph-cache"
if [ -n "$user_state_dir" ]; then
  import_state_flags=(--state-dir "$(native "$user_state_dir")")
  if [ "${CACHE:-false}" = "true" ] && ! under "$(abs_posix "$user_state_dir")" "$cache_root"; then
    echo "::warning title=bgraph::cache is on, but --state-dir in args keeps bgraph's state in $user_state_dir, outside $(native "$cache_root") which is what gets cached: nothing will be restored next run"
  fi
elif [ "${CACHE:-false}" = "true" ]; then
  if ! supports_state_dir; then
    echo "::warning title=bgraph::cache is on, but this bgraph release has no --state-dir or BGRAPH_CACHE_DIR: nothing is cached (use a newer version)"
  else
    mkdir -p "$cache_root"
    preset_cache=""
    if [ -z "${BGRAPH_CACHE_DIR:-}" ]; then
      export BGRAPH_CACHE_DIR="$(native "$cache_root")"
    elif ! under "$(abs_posix "$BGRAPH_CACHE_DIR")" "$cache_root"; then
      preset_cache=$BGRAPH_CACHE_DIR
    fi
    if [ -n "${GITHUB_WORKSPACE:-}" ]; then
      ws_dir=$(cd "$(posix "$GITHUB_WORKSPACE")" 2>/dev/null && pwd -P || true)
      repo_top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null || true)
      if [ -n "$ws_dir" ] && [ -n "$repo_top" ]; then
        repo_top=$(cd "$repo_top" 2>/dev/null && pwd -P || printf '%s' "$repo_top")
        if [ "$repo_top" = "$ws_dir" ]; then
          mkdir -p "$cache_root/workspace"
          ws_state="$(native "$cache_root/workspace")"
          import_state_flags=(--state-dir "$ws_state")
          cmd_state_flags=(--state-dir "$ws_state")
        fi
      fi
    fi
    if [ "${#cmd_state_flags[@]}" -eq 0 ] && [ -n "$preset_cache" ]; then
      echo "::warning title=bgraph::cache is on, but BGRAPH_CACHE_DIR=$preset_cache keeps bgraph's state outside $(native "$cache_root") which is what gets cached: nothing will be restored next run"
    fi
  fi
fi

out=$(mktemp -d "$tmp/bgraph-XXXXXX") # one directory per invocation: several steps may use the action
json="$out/bgraph.json"
script="$out/commands.sh"
: >"$script"
scope=""
commands=""
clean=""
records=""
if [ -n "${RECORDS:-}" ]; then
  records=$(posix "$RECORDS")
fi

# Records made elsewhere (mode record on the default branch) feed the dynamic layer of the other modes. They are
# optional: without them nothing is narrowed, which is always safe, so a missing or unreadable file is not an error.
if [ "$mode" != "record" ] && [ -n "$records" ]; then
  if [ -f "$records" ]; then
    "$bin" dynamic import --root "$root" ${import_state_flags[@]+"${import_state_flags[@]}"} "$records" ||
      echo "::warning title=bgraph::cannot import the records in $RECORDS; the dynamic layer will not narrow"
  else
    echo "::notice title=bgraph::no records file at $RECORDS (nothing to import)"
  fi
fi

# Top-level fields of the JSON output (jq when available; the output is indented by two spaces otherwise).
field() {
  if command -v jq >/dev/null 2>&1; then
    jq -r --arg k "$1" 'if .[$k] == null then empty else .[$k] | tostring end' "$json" | tr -d '\r'
  else
    sed -n "s/^  \"$1\": \"\{0,1\}\([^\",]*\)\"\{0,1\},\{0,1\}\$/\1/p" "$json" | head -n 1 | tr -d '\r'
  fi
}

code=0
case "$mode" in
  command)
    "$bin" command --root "$root" ${cmd_state_flags[@]+"${cmd_state_flags[@]}"} --base "$base" --json ${extra[@]+"${extra[@]}"} >"$json" || code=$?
    [ "$code" -eq 0 ] || err "bgraph command failed (exit $code)"
    scope=$(field scope)
    has_cmds=0
    if command -v jq >/dev/null 2>&1; then
      notes=$(jq -r '.notes[]? // empty' "$json" | tr -d '\r')
      commands=$(jq -r '.commands[]?.shell // empty' "$json" | tr -d '\r')
      if [ -z "$commands" ] && jq -e '(.commands // [] | length) > 0' "$json" >/dev/null 2>&1; then
        has_cmds=1
      fi
    else
      notes=$(json_array_lines notes "$json")
      commands=$(json_array_lines shell "$json")
      if [ -z "$commands" ] && grep -q '^      "argv": \[' "$json"; then
        has_cmds=1
      fi
    fi
    # Backward compatibility with older bgraph releases whose `command --json` omits `shell`.
    if [ -z "$commands" ] && [ "$has_cmds" -eq 1 ]; then
      "$bin" command --root "$root" ${cmd_state_flags[@]+"${cmd_state_flags[@]}"} --base "$base" ${extra[@]+"${extra[@]}"} >"$out/commands.txt" || code=$?
      [ "$code" -eq 0 ] || err "bgraph command failed (exit $code)"
      commands=$(grep -v '^#' "$out/commands.txt" | grep -v '^[[:space:]]*$' | tr -d '\r' || true)
    fi
    printf '# scope: %s\n' "$scope"
    if [ -n "$notes" ]; then
      while IFS= read -r n; do
        printf '# %s\n' "$n"
      done <<<"$notes"
    fi
    [ -z "$commands" ] || printf '%s\n' "$commands"
    { echo "set -e"; [ -z "$commands" ] || printf '%s\n' "$commands"; } >"$script"
    ;;
  affected)
    "$bin" affected --root "$root" ${cmd_state_flags[@]+"${cmd_state_flags[@]}"} --base "$base" --json ${extra[@]+"${extra[@]}"} >"$json" || code=$?
    [ "$code" -eq 0 ] || err "bgraph affected failed (exit $code)"
    ;;
  audit)
    "$bin" audit --root "$root" ${cmd_state_flags[@]+"${cmd_state_flags[@]}"} --base "$base" --head HEAD --json ${extra[@]+"${extra[@]}"} >"$json" || code=$?
    case "$code" in
      0) ;;
      3) echo "::warning title=bgraph audit::a failed test lies outside the selection (or, with --strict, could not be mapped); see $(native "$json")" ;;
      *) err "bgraph audit failed (exit $code)" ;;
    esac
    cat "$json"
    ;;
  record)
    [ -n "$records" ] || records="$out/records.jsonl"
    mkdir -p "$(dirname "$records")"
    records="$(cd "$(dirname "$records")" && pwd)/$(basename "$records")"
    "$bin" record --root "$root" ${cmd_state_flags[@]+"${cmd_state_flags[@]}"} --out "$records" --json ${extra[@]+"${extra[@]}"} >"$json" || code=$?
    [ "$code" -eq 0 ] || err "bgraph record failed (exit $code)"
    cat "$json"
    ;;
esac

full=""
if [ "$mode" != "record" ]; then
  if [ -z "${scope:-}" ]; then
    scope=$(field scope)
  fi
  [ -n "$scope" ] || err "no scope in the bgraph output"
  [ "$mode" = "audit" ] && clean=$(field clean)
  full=false
  [ "$scope" = "full" ] && full=true
fi

delim="bgraph_$(date +%s)_$RANDOM$RANDOM"
{
  echo "scope=$scope"
  echo "full=$full"
  echo "json=$(native "$json")"
  echo "script=$(native "$script")"
  echo "clean=$clean"
  if [ "$mode" = "record" ]; then echo "records=$(native "$records")"; else echo "records="; fi
  echo "commands<<$delim"
  [ -z "$commands" ] || printf '%s\n' "$commands"
  echo "$delim"
} >>"$GITHUB_OUTPUT"

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    echo "### bgraph ($mode)"
    echo
    if [ "$mode" = "record" ]; then
      echo "Recorded $(field recorded) of $(field units) units: $(field complete) complete, $(field incomplete) incomplete, $(field failed) failed (records: \`$(native "$records")\`)"
    else
      echo "Scope: \`$scope\` (base \`$base\`)"
      if [ "$full" = "true" ]; then
        echo
        echo "The full test suite must run."
      elif [ -n "$commands" ]; then
        echo
        echo '```sh'
        printf '%s\n' "$commands"
        echo '```'
      fi
      [ -z "$clean" ] || { echo; echo "Audit clean: \`$clean\`"; }
    fi
  } >>"$GITHUB_STEP_SUMMARY"
fi
