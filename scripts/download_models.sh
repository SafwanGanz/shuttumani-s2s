#!/usr/bin/env bash
set -euo pipefail

# Downloads verified CPU-friendly models for shuttumani-s2s:
#   1. Silero VAD (sherpa-onnx release)
#   2. Malayalam IndicConformer INT8 (sherpa-onnx NeMo-CTC)
#   3. Qwen3-0.6B-Q4_K_M.gguf (unsloth/Qwen3-0.6B-GGUF)

MODELS_DIR="${1:-models}"
mkdir -p "${MODELS_DIR}/indicconformer-ml-int8"

echo "==> Downloading Silero VAD (silero_vad.onnx)..."
curl -fSL -o "${MODELS_DIR}/silero_vad.onnx" \
  "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx"

echo "==> Downloading Qwen3-0.6B-Q4_K_M.gguf..."
curl -fSL -o "${MODELS_DIR}/Qwen3-0.6B-Q4_K_M.gguf" \
  "https://huggingface.co/unsloth/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q4_K_M.gguf"

echo "==> Downloading Malayalam IndicConformer INT8 (sherpa-onnx)..."
echo "    Source: https://huggingface.co/akm9191/sherpa-onnx-indicconformer-ml-int8"
if command -v hf &>/dev/null; then
  hf download akm9191/sherpa-onnx-indicconformer-ml-int8 \
    --local-dir "${MODELS_DIR}/indicconformer-ml-int8"
else
  curl -fSL -o "${MODELS_DIR}/indicconformer-ml-int8/model.int8.onnx" \
    "https://huggingface.co/akm9191/sherpa-onnx-indicconformer-ml-int8/resolve/main/model.int8.onnx"
  curl -fSL -o "${MODELS_DIR}/indicconformer-ml-int8/tokens.txt" \
    "https://huggingface.co/akm9191/sherpa-onnx-indicconformer-ml-int8/resolve/main/tokens.txt"
fi

echo "==> Models downloaded to ${MODELS_DIR}:"
ls -lh "${MODELS_DIR}" "${MODELS_DIR}/indicconformer-ml-int8"
