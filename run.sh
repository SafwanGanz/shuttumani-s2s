#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

if [ ! -f .env ]; then
  echo "ERROR: .env not found. Copy .env.example to .env and set SHUTTUMANI_API_KEYS."
  exit 1
fi

set -a
# shellcheck disable=SC1091
source .env
set +a

LLAMA_DIR="./bin/llama-cpp/llama-b13726"
LLAMA_BIN="${LLAMA_DIR}/llama-server"
LLAMA_MODEL="./models/Qwen3-0.6B-Q4_K_M.gguf"
S2S_BIN="./bin/shuttumani-s2s"

if [ ! -x "$LLAMA_BIN" ]; then
  LLAMA_BIN="$(command -v llama-server || true)"
fi
if [ -z "$LLAMA_BIN" ]; then
  echo "ERROR: llama-server binary not found."
  exit 1
fi
if [ ! -f "$LLAMA_MODEL" ]; then
  echo "ERROR: LLM model not found at $LLAMA_MODEL. Run: bash scripts/download_models.sh models"
  exit 1
fi
if [ ! -x "$S2S_BIN" ]; then
  echo "ERROR: $S2S_BIN not found. Run: make build"
  exit 1
fi

LLAMA_PID=""
cleanup() {
  echo ""
  echo "==> Stopping services..."
  if [ -n "$LLAMA_PID" ] && kill -0 "$LLAMA_PID" 2>/dev/null; then
    kill "$LLAMA_PID" 2>/dev/null || true
    wait "$LLAMA_PID" 2>/dev/null || true
  fi
  echo "==> Stopped."
}
trap cleanup EXIT INT TERM

echo "==> Starting llama-server (Qwen3-0.6B-Q4_K_M) on 127.0.0.1:8081..."
LD_LIBRARY_PATH="${LLAMA_DIR}:${LD_LIBRARY_PATH:-}" \
  "$LLAMA_BIN" \
  -m "$LLAMA_MODEL" \
  --host 127.0.0.1 \
  --port 8081 \
  -t 2 \
  -c 2048 \
  --no-webui \
  >/tmp/shuttumani-llama.log 2>&1 &
LLAMA_PID=$!

for i in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:8081/health >/dev/null 2>&1; then
    echo "==> llama-server is ready (logs: /tmp/shuttumani-llama.log)"
    break
  fi
  if ! kill -0 "$LLAMA_PID" 2>/dev/null; then
    echo "ERROR: llama-server exited early. Logs:"
    tail -n 30 /tmp/shuttumani-llama.log
    exit 1
  fi
  sleep 0.5
done

HOST="${SHUTTUMANI_HOST:-127.0.0.1}"
PORT="${SHUTTUMANI_PORT:-8080}"
echo ""
echo "==> Starting shuttumani-s2s on http://${HOST}:${PORT}"
echo "==> Playground: http://${HOST}:${PORT}/playground/"
echo "==> Press Ctrl+C to stop both llama-server and shuttumani-s2s."
echo ""

"$S2S_BIN" -config "${SHUTTUMANI_CONFIG:-config.yaml}"
