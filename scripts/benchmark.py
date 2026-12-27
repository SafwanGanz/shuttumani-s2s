#!/usr/bin/env python3
"""
Real latency benchmark for shuttumani-s2s REST endpoints.
Measures actual TTFB/total time against a live server. No mocked numbers.
"""

import argparse
import json
import time
import urllib.request


def bench_tts(base_url: str, api_key: str, text: str, fmt: str) -> None:
    url = f"{base_url}/v1/audio/speech"
    payload = json.dumps({
        "input": text,
        "voice": "ml-IN-SobhanaNeural",
        "response_format": fmt,
    }).encode("utf-8")
    req = urllib.request.Request(
        url,
        data=payload,
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
        },
    )
    t0 = time.perf_counter()
    first_byte = None
    total_bytes = 0
    with urllib.request.urlopen(req, timeout=30) as resp:
        while True:
            chunk = resp.read(4096)
            if not chunk:
                break
            if first_byte is None:
                first_byte = (time.perf_counter() - t0) * 1000.0
            total_bytes += len(chunk)
    total_ms = (time.perf_counter() - t0) * 1000.0
    print(f"TTS [{fmt}] first_audio={first_byte:.1f}ms total={total_ms:.1f}ms bytes={total_bytes}")


def bench_llm(base_url: str, api_key: str, prompt: str) -> None:
    url = f"{base_url}/v1/chat/completions"
    payload = json.dumps({
        "messages": [{"role": "user", "content": prompt}],
        "stream": True,
        "max_tokens": 80,
    }).encode("utf-8")
    req = urllib.request.Request(
        url,
        data=payload,
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
        },
    )
    t0 = time.perf_counter()
    first_tok = None
    chunks = 0
    with urllib.request.urlopen(req, timeout=60) as resp:
        for raw in resp:
            line = raw.decode("utf-8", errors="replace").strip()
            if line.startswith("data:") and "[DONE]" not in line:
                if first_tok is None:
                    first_tok = (time.perf_counter() - t0) * 1000.0
                chunks += 1
    total_ms = (time.perf_counter() - t0) * 1000.0
    print(f"LLM [stream] first_token={first_tok or 0:.1f}ms total={total_ms:.1f}ms chunks={chunks}")


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", default="http://127.0.0.1:8080")
    parser.add_argument("--api-key", required=True)
    parser.add_argument("--text", default="ഹലോ! ഞാൻ മീരയാണ്. ഇന്ന് എങ്ങനെയുണ്ട്?")
    parser.add_argument("--format", default="mp3", choices=["mp3", "pcm", "wav", "opus"])
    args = parser.parse_args()

    bench_llm(args.url, args.api_key, "ഹായ് മീര, എങ്ങനെയുണ്ട്?")
    bench_tts(args.url, args.api_key, args.text, args.format)


if __name__ == "__main__":
    main()
