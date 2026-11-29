#!/usr/bin/env bash
# CI gate: time the full ahoy/test integration suite and enforce a wall-clock
# budget. Set AHOY_SKIP_FULL_SUITE_GATE=1 to skip on constrained runners, or
# AHOY_FULL_SUITE_BUDGET_SECONDS to override the threshold.
set -uo pipefail

if [[ "${AHOY_SKIP_FULL_SUITE_GATE:-}" == "1" ]]; then
  echo "SKIP full-suite timing gate (AHOY_SKIP_FULL_SUITE_GATE=1)"
  exit 0
fi

budget="${AHOY_FULL_SUITE_BUDGET_SECONDS:-120}"
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_dir="$(cd "$script_dir/.." && pwd)"
test_dir="$repo_dir/test"
log="${TMPDIR:-/tmp}/ahoy-full-suite-gate.log"

cd "$test_dir" || { echo "FAIL cannot enter $test_dir"; exit 1; }

start=$(date +%s)
if go test -count=1 ./... >"$log" 2>&1; then
  ok=1
else
  ok=0
fi
elapsed=$(( $(date +%s) - start ))

if [[ "$ok" -ne 1 ]]; then
  echo "FAIL full suite did not pass (see $log)"
  tail -40 "$log"
  exit 1
fi
if (( elapsed > budget )); then
  echo "FAIL full suite took ${elapsed}s, budget ${budget}s"
  exit 1
fi
echo "PASS full suite ${elapsed}s (budget ${budget}s); output: $log"
