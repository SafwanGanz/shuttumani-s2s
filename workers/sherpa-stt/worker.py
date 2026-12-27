#!/usr/bin/env python3
"""
Persistent sherpa-onnx STT (Malayalam IndicConformer INT8 NeMo-CTC) and
Silero VAD worker for shuttumani-s2s.

Models are loaded ONCE at startup and reused across all requests for low RAM
and low CPU latency on a 2 vCPU / 4 GB RAM VM.

Binary stdio protocol:
  Request (stdin):
    [1 byte cmd][4 byte big-endian id_len][4 byte big-endian payload_len][id utf8][payload bytes]
    cmd == 'T': Transcribe 16 kHz mono float32 little-endian PCM payload.
    cmd == 'V': Score a 16 kHz mono float32 window with Silero VAD (optional).
    cmd == 'P': Ping.
    cmd == 'Q': Shutdown.

  Response (stdout):
    Newline-delimited JSON:
      {"event":"ready","stt_loaded":true,"vad_loaded":true,"sample_rate":16000}
      {"id":"...","event":"transcript","text":"...","duration_ms":123.4}
      {"id":"...","event":"vad","probability":0.92}
      {"id":"...","event":"pong"}
      {"id":"...","event":"error","message":"..."}
"""

import argparse
import json
import os
import struct
import sys
import time
import traceback

try:
    import numpy as np
except ImportError as exc:
    sys.stderr.write(f"numpy import failed: {exc}\n")
    sys.exit(2)

try:
    import sherpa_onnx
except ImportError as exc:
    sys.stderr.write(f"sherpa_onnx import failed: {exc}. Install with: pip install -r requirements.txt\n")
    sys.exit(2)


def write_json(obj: dict) -> None:
    line = json.dumps(obj, ensure_ascii=False) + "\n"
    sys.stdout.write(line)
    sys.stdout.flush()


def read_exact(stream, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = stream.read(n - len(buf))
        if not chunk:
            return b""
        buf.extend(chunk)
    return bytes(buf)


def load_recognizer(model_path: str, tokens_path: str, num_threads: int, decoding_method: str):
    if not os.path.isfile(model_path):
        raise FileNotFoundError(f"STT model not found: {model_path}")
    if not os.path.isfile(tokens_path):
        raise FileNotFoundError(f"STT tokens not found: {tokens_path}")

    return sherpa_onnx.OfflineRecognizer.from_nemo_ctc(
        model=model_path,
        tokens=tokens_path,
        num_threads=max(1, num_threads),
        sample_rate=16000,
        feature_dim=80,
        decoding_method=decoding_method or "greedy_search",
        provider="cpu",
    )


def load_silero_vad(vad_model_path: str, threshold: float, min_silence_s: float, min_speech_s: float, window_size: int):
    if not vad_model_path or not os.path.isfile(vad_model_path):
        return None
    cfg = sherpa_onnx.VadModelConfig()
    cfg.silero_vad.model = vad_model_path
    cfg.silero_vad.threshold = threshold
    cfg.silero_vad.min_silence_duration = min_silence_s
    cfg.silero_vad.min_speech_duration = min_speech_s
    cfg.silero_vad.window_size = window_size
    cfg.sample_rate = 16000
    cfg.num_threads = 1
    cfg.provider = "cpu"
    return sherpa_onnx.VoiceActivityDetector(cfg, buffer_size_in_seconds=30)


def main() -> None:
    parser = argparse.ArgumentParser(description="Persistent sherpa-onnx Malayalam STT + Silero VAD worker")
    parser.add_argument("--model", required=True, help="Path to model.int8.onnx or model.onnx")
    parser.add_argument("--tokens", required=True, help="Path to tokens.txt")
    parser.add_argument("--num-threads", type=int, default=2)
    parser.add_argument("--decoding-method", default="greedy_search")
    parser.add_argument("--vad-model", default="")
    parser.add_argument("--vad-threshold", type=float, default=0.5)
    parser.add_argument("--vad-min-silence", type=float, default=0.55)
    parser.add_argument("--vad-min-speech", type=float, default=0.25)
    parser.add_argument("--vad-window-size", type=int, default=512)
    args = parser.parse_args()

    try:
        recognizer = load_recognizer(args.model, args.tokens, args.num_threads, args.decoding_method)
        vad = load_silero_vad(
            args.vad_model,
            args.vad_threshold,
            args.vad_min_silence,
            args.vad_min_speech,
            args.vad_window_size,
        )
    except Exception as exc:
        write_json({"event": "error", "message": f"model load failed: {exc}"})
        sys.stderr.write(traceback.format_exc() + "\n")
        sys.stderr.flush()
        sys.exit(1)

    write_json({
        "event": "ready",
        "stt_loaded": True,
        "vad_loaded": vad is not None,
        "sample_rate": 16000,
    })

    stdin = sys.stdin.buffer
    while True:
        hdr = read_exact(stdin, 9)
        if not hdr:
            break
        cmd_byte, id_len, payload_len = struct.unpack(">cII", hdr)
        req_id = read_exact(stdin, id_len).decode("utf-8", errors="replace") if id_len > 0 else ""
        payload = read_exact(stdin, payload_len) if payload_len > 0 else b""
        if len(payload) != payload_len:
            break

        if cmd_byte == b"P":
            write_json({"id": req_id, "event": "pong"})
        elif cmd_byte == b"Q":
            break
        elif cmd_byte == b"T":
            try:
                t0 = time.perf_counter()
                samples = np.frombuffer(payload, dtype="<f4")
                if samples.size == 0:
                    write_json({"id": req_id, "event": "transcript", "text": "", "duration_ms": 0.0})
                    continue
                stream = recognizer.create_stream()
                stream.accept_waveform(16000, samples)
                recognizer.decode_stream(stream)
                text = (stream.result.text or "").strip()
                dt_ms = (time.perf_counter() - t0) * 1000.0
                write_json({"id": req_id, "event": "transcript", "text": text, "duration_ms": round(dt_ms, 2)})
            except Exception as exc:
                write_json({"id": req_id, "event": "error", "message": str(exc)})
        elif cmd_byte == b"V":
            if vad is None:
                write_json({"id": req_id, "event": "error", "message": "silero vad model not loaded"})
                continue
            try:
                samples = np.frombuffer(payload, dtype="<f4")
                vad.accept_waveform(samples)
                is_speech = vad.is_speech_detected()
                has_segment = not vad.empty()
                segment_bytes = b""
                if has_segment:
                    seg = vad.front
                    vad.pop()
                    arr = np.asarray(seg.samples, dtype="<f4")
                    segment_bytes = arr.tobytes()
                write_json({
                    "id": req_id,
                    "event": "vad",
                    "speech": bool(is_speech),
                    "has_segment": bool(has_segment),
                    "segment_samples": len(segment_bytes) // 4,
                })
                if has_segment:
                    # Send raw float32 segment immediately after the JSON line with length prefix?
                    # Keep control responses pure JSON; Go side buffers speech per session.
                    pass
            except Exception as exc:
                write_json({"id": req_id, "event": "error", "message": str(exc)})
        else:
            write_json({"id": req_id, "event": "error", "message": f"unknown cmd: {cmd_byte!r}"})


if __name__ == "__main__":
    main()
