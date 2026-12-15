#!/usr/bin/env bash
# Reproducible 10-commit coding-agent session benchmark:
# Compares `--transport archive --bundle-shards 16` vs `--transport cas` (cold & warm `--local-cas-dir`)
# over live HTTP against `agent-build-reuse-server` on a realistic 100-module Gradle project tree.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

MODULES="${MODULES:-100}"
FILES_PER_MODULE="${FILES_PER_MODULE:-120}"
COMMITS="${COMMITS:-10}"
EDITED_MODULES_PER_COMMIT="${EDITED_MODULES_PER_COMMIT:-2}"

TMP_ROOT="$(mktemp -d)"
trap 'kill ${SERVER_PID:-} 2>/dev/null || true; rm -rf "$TMP_ROOT"' EXIT

echo "==> Building native Go CLI & server..."
(cd "$REPO_ROOT/cli" && go build -o "$TMP_ROOT/agent-build-reuse" ./cmd/agent-build-reuse && go build -o "$TMP_ROOT/agent-build-reuse-server" ./cmd/agent-build-reuse-server)

run_mode() {
  local MODE="$1" # archive | cas
  local PORT="$2"
  local STORE_DIR="$TMP_ROOT/server-store-$MODE"
  local WS_DIR="$TMP_ROOT/ws-$MODE"
  local LOCAL_CAS_DIR="$TMP_ROOT/local-cas-$MODE"
  mkdir -p "$STORE_DIR" "$WS_DIR" "$LOCAL_CAS_DIR"

  ABR_STORAGE_DIR="$STORE_DIR" \
  ABR_REPOSITORY_ID="bench/multi-commit" \
  ABR_NAMESPACE="default" \
  ABR_PRODUCER_TOKEN="prod-tok" \
  ABR_CI_READ_TOKEN="ci-tok" \
  ABR_SIGNING_SECRET="bench-hmac" \
  PORT="$PORT" \
  "$TMP_ROOT/agent-build-reuse-server" >"$TMP_ROOT/server-$MODE.log" 2>&1 &
  SERVER_PID=$!

  local READY=0
  for _ in $(seq 1 50); do
    if curl -fsS "http://127.0.0.1:${PORT}/v1/health" >/dev/null 2>&1; then
      READY=1
      break
    fi
    sleep 0.1
  done
  if [[ "$READY" != "1" ]]; then
    echo "Server failed to start on port $PORT:" >&2
    cat "$TMP_ROOT/server-$MODE.log" >&2
    exit 1
  fi

  # Initialize synthetic 100-module Gradle workspace with realistic output files
  (
    cd "$WS_DIR"
    git init -q
    git config user.name "bench"
    git config user.email "bench@example.com"
    printf '**/build/\n.agent-build-reuse/\n' > .gitignore
    echo "rootProject.name = \"bench\"" > settings.gradle.kts
    for m in $(seq 1 "$MODULES"); do
      mod=$(printf "mod-%03d" "$m")
      mkdir -p "$mod/src/main/kotlin" "$mod/build/classes/kotlin/main" "$mod/build/libs"
      echo "package bench.$mod; class Source$m" > "$mod/src/main/kotlin/Source$m.kt"
      echo "include(\":$mod\")" >> settings.gradle.kts
      # Populate realistic compiled .class / metadata files (~5 KB average -> ~60 MB total across 100 modules)
      python3 - "$mod" "$FILES_PER_MODULE" <<'PY'
import os, sys, hashlib
mod, n = sys.argv[1], int(sys.argv[2])
base = os.path.join(mod, "build", "classes", "kotlin", "main")
for i in range(n):
    seed = hashlib.sha256(f"{mod}:{i}:v1".encode()).digest()
    # 5 KiB deterministic pseudo-bytecode payload (moderately compressible like JVM .class files)
    payload = (seed * 64 + (b"\x00\x01\xca\xfe\xba\xbe" * 512))[:5120]
    with open(os.path.join(base, f"Class{i:03d}.class"), "wb") as f:
        f.write(payload)
PY
    done
    git add .
    git commit -q -m "commit 1: initial 100-module project"
  )

  # Build --paths-file once
  local PATHS_FILE="$TMP_ROOT/paths-$MODE.txt"
  for m in $(seq 1 "$MODULES"); do
    printf "mod-%03d/build\n" "$m" >> "$PATHS_FILE"
  done

  local TOTAL_CAP_MS=0
  local TOTAL_COLD_RESTORE_MS=0
  local TOTAL_WARM_RESTORE_MS=0

  echo ""
  echo "### Mode: $MODE ($MODULES modules, $FILES_PER_MODULE files/module, $COMMITS commits)"
  echo "| Commit | Edited Modules | Capture (ms) | Cold Restore (ms) | Warm Local-CAS Restore (ms) | Server Disk (MB) | Metrics Uploaded (MB) |"
  echo "| ---: | --- | ---: | ---: | ---: | ---: | ---: |"

  for c in $(seq 1 "$COMMITS"); do
    local EDITED_DESC="initial ($MODULES)"
    if [[ "$c" -gt 1 ]]; then
      local M1=$(( ((c - 2) * EDITED_MODULES_PER_COMMIT) % MODULES + 1 ))
      local M2=$(( (M1 % MODULES) + 1 ))
      EDITED_DESC="$(printf 'mod-%03d, mod-%03d' "$M1" "$M2")"
      (
        cd "$WS_DIR"
        for m in "$M1" "$M2"; do
          mod=$(printf "mod-%03d" "$m")
          echo "// commit $c" >> "$mod/src/main/kotlin/Source$m.kt"
          python3 - "$mod" "$FILES_PER_MODULE" "$c" <<'PY'
import os, sys, hashlib
mod, n, c = sys.argv[1], int(sys.argv[2]), sys.argv[3]
base = os.path.join(mod, "build", "classes", "kotlin", "main")
for i in range(n):
    seed = hashlib.sha256(f"{mod}:{i}:v{c}".encode()).digest()
    payload = (seed * 64 + (b"\x00\x01\xca\xfe\xba\xbe" * 512))[:5120]
    with open(os.path.join(base, f"Class{i:03d}.class"), "wb") as f:
        f.write(payload)
PY
        done
        git add .
        git commit -q -m "commit $c: edit $EDITED_DESC"
      )
    fi

    local EXTRA_ARGS=()
    if [[ "$MODE" == "archive" ]]; then
      EXTRA_ARGS+=(--bundle-shards 16)
    fi

    local T0 T1 CAP_MS
    T0=$(python3 -c 'import time; print(int(time.time()*1000))')
    (
      cd "$WS_DIR"
      "$TMP_ROOT/agent-build-reuse" project-state capture \
        --repo bench/multi-commit \
        --namespace default \
        --transport "$MODE" \
        --profile outputs-only \
        --paths-file "$PATHS_FILE" \
        ${EXTRA_ARGS[@]+"${EXTRA_ARGS[@]}"} \
        --remote "http://127.0.0.1:${PORT}" \
        --token prod-tok \
        --signing-secret bench-hmac \
        --publish-checkpoint \
        --bind-commit HEAD >/dev/null
    )
    T1=$(python3 -c 'import time; print(int(time.time()*1000))')
    CAP_MS=$((T1 - T0))
    TOTAL_CAP_MS=$((TOTAL_CAP_MS + CAP_MS))

    # Measure cold CI restore on fresh checkout (commit 1 and commit 10, plus every commit quickly)
    local COLD_WS="$TMP_ROOT/cold-$MODE-$c"
    git clone -q "$WS_DIR" "$COLD_WS"
    T0=$(python3 -c 'import time; print(int(time.time()*1000))')
    (
      cd "$COLD_WS"
      "$TMP_ROOT/agent-build-reuse" restore \
        --repo bench/multi-commit \
        --namespace default \
        --commit HEAD \
        --profile outputs-only \
        --remote "http://127.0.0.1:${PORT}" \
        --token ci-tok \
        --signing-secret bench-hmac >/dev/null
    )
    T1=$(python3 -c 'import time; print(int(time.time()*1000))')
    local COLD_MS=$((T1 - T0))
    TOTAL_COLD_RESTORE_MS=$((TOTAL_COLD_RESTORE_MS + COLD_MS))
    rm -rf "$COLD_WS"

    # Measure warm --local-cas-dir restore on fresh checkout
    local WARM_WS="$TMP_ROOT/warm-$MODE-$c"
    git clone -q "$WS_DIR" "$WARM_WS"
    T0=$(python3 -c 'import time; print(int(time.time()*1000))')
    (
      cd "$WARM_WS"
      "$TMP_ROOT/agent-build-reuse" restore \
        --repo bench/multi-commit \
        --namespace default \
        --commit HEAD \
        --profile outputs-only \
        --local-cas-dir "$LOCAL_CAS_DIR" \
        --remote "http://127.0.0.1:${PORT}" \
        --token ci-tok \
        --signing-secret bench-hmac >/dev/null
    )
    T1=$(python3 -c 'import time; print(int(time.time()*1000))')
    local WARM_MS=$((T1 - T0))
    TOTAL_WARM_RESTORE_MS=$((TOTAL_WARM_RESTORE_MS + WARM_MS))
    rm -rf "$WARM_WS"

    local DISK_MB UP_MB
    DISK_MB=$(du -sk "$STORE_DIR" | awk '{printf "%.2f", $1/1024.0}')
    UP_MB=$(curl -fsS -H "Authorization: Bearer ci-tok" "http://127.0.0.1:${PORT}/v1/metrics" | python3 -c 'import json,sys; d=json.load(sys.stdin); print("{:.2f}".format(d["blobBytesUploaded"]/1048576.0))')
    echo "| $c | $EDITED_DESC | $CAP_MS | $COLD_MS | $WARM_MS | $DISK_MB | $UP_MB |"
  done

  local METRICS
  METRICS=$(curl -fsS -H "Authorization: Bearer ci-tok" "http://127.0.0.1:${PORT}/v1/metrics")
  echo ""
  echo "**Totals ($MODE):** capture=${TOTAL_CAP_MS}ms | coldRestore=${TOTAL_COLD_RESTORE_MS}ms | warmLocalCasRestore=${TOTAL_WARM_RESTORE_MS}ms"
  echo "**Metrics ($MODE):** \`$METRICS\`"

  kill "$SERVER_PID" 2>/dev/null || true
  wait "$SERVER_PID" 2>/dev/null || true
  SERVER_PID=""
}

run_mode archive 18771
run_mode cas 18772
