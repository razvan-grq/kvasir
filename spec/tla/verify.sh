#!/usr/bin/env bash
set -euo pipefail

# Kvasir Protocol v0.1.3 — Formal Verification Suite (Step 2)
# 1. Checks SHA-256 sync against spec/PROTOCOL-V2.md (0.1.3) + SANY syntax/semantics
# 2. Runs 7 pairwise exhaustive Safety + Omega termination suites and 3 parallel-stimuli suites (must PASS)
# 3. Runs 5 Temporal Liveness suites under both OwnerFairStep (Spec) and literal KV-24 fairness (SpecLiteral, TR-26; 10/10 must PASS)
# 4. Verifies 28 single-guard mandatory failing-mutation controls (deterministic -workers 1 -fp 1, exact rc 12/13 & violation line, AND toggle-off PASS)
#
# Usage:
#   bash spec/tla/verify.sh            # full suite (7 safety + 3 parallel + 10 liveness + 28 mutations)
#   bash spec/tla/verify.sh --quick    # fast check (6 safety + 3 parallel + 28 mutations, skips MultiSliceReviews & liveness)

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
TLA_DIR="$ROOT_DIR/spec/tla"
JAR="$TLA_DIR/lib/tla2tools.jar"
SPEC="$TLA_DIR/KvasirProtocol.tla"
PARALLEL_SPEC="$TLA_DIR/KvasirParallel.tla"
PROTO_SPEC="$ROOT_DIR/spec/PROTOCOL-V2.md"
EXPECTED_PROTO_SHA256="ae3fba069bcf32a8b0aff9921c93e145bd345cea645762fc18768d2302998e49"
MODE="${1:-full}"
TLC_TIMEOUT_SEC="${TLC_TIMEOUT_SEC:-900}"

if [[ ! -f "$JAR" ]]; then
  echo "ERROR: tla2tools.jar missing at $JAR"
  echo "Run: bash spec/tla/setup.sh"
  exit 2
fi

if ! command -v java >/dev/null 2>&1; then
  echo "ERROR: java (11+) not found in PATH"
  exit 2
fi

if ! command -v python3 >/dev/null 2>&1; then
  echo "ERROR: python3 not found in PATH"
  exit 2
fi

ACTUAL_SHA256="$(python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$PROTO_SPEC")"
if [[ "$ACTUAL_SHA256" != "$EXPECTED_PROTO_SHA256" ]]; then
  echo "ERROR: spec/PROTOCOL-V2.md SHA-256 drifted!"
  echo "  Expected: $EXPECTED_PROTO_SHA256"
  echo "  Actual:   $ACTUAL_SHA256"
  echo "Update KvasirProtocol.tla, re-verify, and update EXPECTED_PROTO_SHA256 + SKILL.md sync record."
  exit 1
fi

run_tlc_bounded() {
  local log_path="$1"
  shift
  python3 - "$TLC_TIMEOUT_SEC" "$log_path" "$@" <<'PY'
import os, signal, subprocess, sys
timeout_sec = int(sys.argv[1])
log_path = sys.argv[2]
cmd = sys.argv[3:]
with open(log_path, "wb") as out:
    proc = subprocess.Popen(cmd, stdout=out, stderr=subprocess.STDOUT, start_new_session=True)
    try:
        sys.exit(proc.wait(timeout=timeout_sec))
    except subprocess.TimeoutExpired:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
        sys.exit(124)
PY
}

echo "=== [1/4] Spec 0.1.3 SHA-256 Sync & SANY Semantic Check ==="
echo "spec/PROTOCOL-V2.md sha256: $ACTUAL_SHA256 (verified)"
java -cp "$JAR" tla2sany.SANY "$SPEC"
java -cp "$JAR" tla2sany.SANY "$PARALLEL_SPEC"

# Configs with Parallel in their name check KvasirParallel.tla
spec_for() {
  case "$(basename "$1")" in
    *Parallel*) echo "$PARALLEL_SPEC" ;;
    *) echo "$SPEC" ;;
  esac
}

run_expect_pass() {
  local label="$1"
  local cfg="$2"
  local meta
  meta="$(mktemp -d /tmp/tlc_kvasir_pass.XXXXXX)"
  echo ""
  echo "=== PASS CHECK: $label ($(basename "$cfg")) ==="
  local rc=0
  run_tlc_bounded "$meta/out.log" \
    java -XX:+UseParallelGC -cp "$JAR" tlc2.TLC \
      -workers auto -noGenerateSpecTE -cleanup -metadir "$meta" \
      -config "$cfg" "$(spec_for "$cfg")" || rc=$?
  if [[ "$rc" -eq 0 ]]; then
    grep -E "states generated|The depth of the complete state graph|Finished in" "$meta/out.log" | tail -n 3
    rm -rf "$meta"
  elif [[ "$rc" -eq 124 ]]; then
    echo "FAIL: Baseline config $(basename "$cfg") timed out after ${TLC_TIMEOUT_SEC}s!"
    tail -n 30 "$meta/out.log" || true
    rm -rf "$meta"
    exit 1
  else
    echo "FAIL: Baseline config $(basename "$cfg") unexpectedly failed (exit $rc)!"
    cat "$meta/out.log"
    rm -rf "$meta"
    exit 1
  fi
}

extract_expected_prop() {
  local cfg="$1"
  python3 - "$cfg" <<'PY'
import re, sys
text = open(sys.argv[1], "r", encoding="utf-8").read()
m = re.search(r"EXPECT_FAIL:\s*([A-Za-z0-9_]+)", text)
if not m:
    sys.exit(1)
print(m.group(1))
PY
}

run_expect_fail_exact() {
  local cfg="$1"
  local check_toggle_off="${2:-false}"
  local name
  name="$(basename "$cfg" .cfg)"
  local expected_prop
  expected_prop="$(extract_expected_prop "$cfg")"
  local meta
  meta="$(mktemp -d /tmp/tlc_kvasir_fail.XXXXXX)"
  local rc=0
  # TR-20(b) & TR-27: Run failing controls with -workers 1 -fp 1 so BFS state counts and both safety & temporal trace lengths are deterministic across machines
  run_tlc_bounded "$meta/out.log" \
    java -XX:+UseParallelGC -cp "$JAR" tlc2.TLC \
      -workers 1 -fp 1 -noGenerateSpecTE -cleanup -metadir "$meta" \
      -config "$cfg" "$(spec_for "$cfg")" || rc=$?
  if [[ "$rc" -eq 0 ]]; then
    echo "FAIL: Control $name PASSED when it MUST FAIL ($expected_prop)!"
    rm -rf "$meta"
    exit 1
  elif [[ "$rc" -eq 124 ]]; then
    echo "FAIL: Control $name timed out after ${TLC_TIMEOUT_SEC}s!"
    tail -n 30 "$meta/out.log" || true
    rm -rf "$meta"
    exit 1
  elif [[ "$rc" -ne 12 && "$rc" -ne 13 ]]; then
    # TR-20(c): TLC exits 12 on safety/invariant violation and 13 on action/temporal property violation; reject SANY (150/151), deadlock (11), eval (75)
    echo "FAIL: Control $name exited with non-violation TLC code $rc (expected 12 or 13 for $expected_prop):"
    cat "$meta/out.log"
    rm -rf "$meta"
    exit 1
  fi

  local viol_line stats_line trace_len
  viol_line="$(grep -E "^Error: (Invariant|Action property|Temporal property) ${expected_prop} (is|was) violated\." "$meta/out.log" | head -n 1 || true)"
  stats_line="$(grep -E "states generated, [0-9]+ distinct states found" "$meta/out.log" | tail -n 1 || true)"
  trace_len="$(python3 - "$meta/out.log" <<'PY'
import re, sys
t = open(sys.argv[1], "r", encoding="utf-8").read()
nums = [int(x) for x in re.findall(r"^State (\d+):", t, flags=re.M)]
print(max(nums) if nums else 0)
PY
)"

  if [[ -z "$viol_line" ]]; then
    echo "FAIL: Control $name exited $rc, but exact violation line for '$expected_prop' was NOT found!"
    cat "$meta/out.log"
    rm -rf "$meta"
    exit 1
  fi

  rm -rf "$meta"

  local off_note=""
  if [[ "$check_toggle_off" == "true" ]]; then
    local meta_off
    meta_off="$(mktemp -d /tmp/tlc_kvasir_off.XXXXXX)"
    python3 - "$cfg" "$meta_off/off.cfg" <<'PY'
import re, sys
src = open(sys.argv[1], "r", encoding="utf-8").read()
patched = re.sub(r"^(\s*Mut[A-Za-z0-9_]+\s*=\s*)TRUE\b", r"\1FALSE", src, flags=re.M)
assert patched != src, "No Mut* = TRUE line found to toggle off"
open(sys.argv[2], "w", encoding="utf-8").write(patched)
PY
    local rc_off=0
    run_tlc_bounded "$meta_off/out.log" \
      java -XX:+UseParallelGC -cp "$JAR" tlc2.TLC \
        -workers auto -noGenerateSpecTE -cleanup -metadir "$meta_off" \
        -config "$meta_off/off.cfg" "$(spec_for "$cfg")" || rc_off=$?
    if [[ "$rc_off" -ne 0 ]]; then
      echo "FAIL: Control $name STILL FAILED even with Mut* toggled to FALSE (exit $rc_off)!"
      cat "$meta_off/out.log"
      rm -rf "$meta_off"
      exit 1
    fi
    local off_distinct
    off_distinct="$(python3 - "$meta_off/out.log" <<'PY'
import re, sys
t = open(sys.argv[1], "r", encoding="utf-8").read()
m = re.findall(r"([0-9,]+) distinct states found", t)
print(m[-1] if m else "?")
PY
)"
    off_note=" | toggle-off PASS (${off_distinct} distinct)"
    rm -rf "$meta_off"
  fi

  printf "  [CAUGHT] %-44s -> exit %d: %s [%s-state trace; %s]%s\n" "$name" "$rc" "$viol_line" "$trace_len" "$stats_line" "$off_note"
}

run_expect_pass_literal_liveness() {
  local label="$1"
  local cfg="$2"
  local tmp_dir tmp_cfg
  tmp_dir="$(mktemp -d /tmp/tlc_kvasir_lit.XXXXXX)"
  tmp_cfg="$tmp_dir/$(basename "$cfg")"
  python3 - "$cfg" "$tmp_cfg" <<'PY'
import sys
src = open(sys.argv[1], "r", encoding="utf-8").read()
assert "SPECIFICATION Spec\n" in src
open(sys.argv[2], "w", encoding="utf-8").write(src.replace("SPECIFICATION Spec\n", "SPECIFICATION SpecLiteral\n", 1))
PY
  run_expect_pass "$label [SpecLiteral]" "$tmp_cfg"
  rm -rf "$tmp_dir"
}

echo ""
if [[ "$MODE" != "--quick" ]]; then
  echo "=== [2/4] Baseline Pairwise Safety & Termination Suites (7/7, then 3/3 parallel must PASS) ==="
else
  echo "=== [2/4] Baseline Pairwise Safety & Termination Suites (6/6 quick, then 3/3 parallel must PASS; MultiSliceReviews in full) ==="
fi
run_expect_pass "Peer rework and reset lease preservation" "$TLA_DIR/baselines/KvasirSafetyRebase.cfg"
run_expect_pass "3-Family Reviews/Tiebreak x Halt/Strict x Drain x Crash x Sync" "$TLA_DIR/baselines/KvasirSafety.cfg"
run_expect_pass "3-Family Multi-Round Rework x Reviews/Override x Crash x Sync" "$TLA_DIR/baselines/KvasirSafetyRework.cfg"
run_expect_pass "3-Family Multi-Round Rework x Reviews/Tiebreak x Halt/Strict" "$TLA_DIR/baselines/KvasirSafetyReworkHalt.cfg"
run_expect_pass "2-Family Verifier Wrap (SR-07) x Rework x Empty Deliver x Drain x Crash" "$TLA_DIR/baselines/KvasirSafetyTwoFamilyWrap.cfg"
run_expect_pass "2-Slice Disjoint Scopes x DLQ x Red-Land Fix x Empty Deliver x Crash" "$TLA_DIR/baselines/KvasirSafetyMultiSlice.cfg"
run_expect_pass "3 Parallel Stimuli x Any Order x Failed Runs x Outside Push" "$TLA_DIR/baselines/ParallelAnyOrder.cfg"
run_expect_pass "4 Parallel Stimuli x Landings First: No Retest" "$TLA_DIR/baselines/ParallelLandFirst.cfg"
run_expect_pass "3 Parallel Stimuli x One Worker: Every Stimulus Ends" "$TLA_DIR/baselines/ParallelProgress.cfg"
if [[ "$MODE" != "--quick" ]]; then
  run_expect_pass "3-Family Reviews & Tiebreak x 2 Concurrent Slices (TR-05)" "$TLA_DIR/baselines/KvasirSafetyMultiSliceReviews.cfg"
fi

if [[ "$MODE" != "--quick" ]]; then
  echo ""
  echo "=== [3/4] Baseline Temporal Liveness KV-24 L1 & L2: Strategy (Spec, 5/5) + Literal KV-24 (SpecLiteral, 5/5, TR-26) ==="
  run_expect_pass "L1 & L2 [Spec]: Lease, Renewal Cap, Wrap, Halt/Resume, Drain, Crash & Reviews" "$TLA_DIR/baselines/KvasirLiveness.cfg"
  run_expect_pass "L1 & L2 [Spec]: Multi-Round Rework, Reviews, Halt/Resume & Sync Land" "$TLA_DIR/baselines/KvasirLivenessRework.cfg"
  run_expect_pass "L1 & L2 [Spec]: 3-Family Verify, Tiebreak, Override & Mid-Commit Crashes" "$TLA_DIR/baselines/KvasirLivenessTiebreak.cfg"
  run_expect_pass "L1 & L2 [Spec]: 2-Slice Concurrent Dispatch, Disjoint Scopes & Reviews (TR-05)" "$TLA_DIR/baselines/KvasirLivenessMultiSlice.cfg"
  run_expect_pass "L1 & L2 [Spec]: Red-Land pending_head Crash Recovery & Fix/Empty Slice (TR-21)" "$TLA_DIR/baselines/KvasirLivenessRedLandCrash.cfg"

  run_expect_pass_literal_liveness "L1 & L2: Lease, Renewal Cap, Wrap, Halt/Resume, Drain, Crash & Reviews" "$TLA_DIR/baselines/KvasirLiveness.cfg"
  run_expect_pass_literal_liveness "L1 & L2: Multi-Round Rework, Reviews, Halt/Resume & Sync Land" "$TLA_DIR/baselines/KvasirLivenessRework.cfg"
  run_expect_pass_literal_liveness "L1 & L2: 3-Family Verify, Tiebreak, Override & Mid-Commit Crashes" "$TLA_DIR/baselines/KvasirLivenessTiebreak.cfg"
  run_expect_pass_literal_liveness "L1 & L2: 2-Slice Concurrent Dispatch, Disjoint Scopes & Reviews (TR-05)" "$TLA_DIR/baselines/KvasirLivenessMultiSlice.cfg"
  run_expect_pass_literal_liveness "L1 & L2: Red-Land pending_head Crash Recovery & Fix/Empty Slice (TR-21)" "$TLA_DIR/baselines/KvasirLivenessRedLandCrash.cfg"
else
  echo ""
  echo "=== [3/4] Skipping MultiSliceReviews & Liveness (--quick) ==="
fi

echo ""
echo "=== [4/4] Mandatory Single-Guard Failing-Mutation Controls (28/28 must fail on exact property & pass with toggle OFF) ==="
for mut_cfg in "$TLA_DIR"/mutations/Mut*.cfg; do
  run_expect_fail_exact "$mut_cfg" "true"
done

echo ""
if [[ "$MODE" != "--quick" ]]; then
  echo "ALL KVASIR 0.1.3 TLA+ BASELINES (7 SAFETY + 3 PARALLEL + 5 STRATEGY LIVENESS + 5 LITERAL LIVENESS) AND MUTATION CONTROLS (28/28 + 28/28 TOGGLE-OFF) VERIFIED."
else
  echo "QUICK KVASIR 0.1.3 TLA+ BASELINES (6/6 + 3/3 PARALLEL) AND MUTATION CONTROLS (28/28 + 28/28 TOGGLE-OFF) VERIFIED."
fi
