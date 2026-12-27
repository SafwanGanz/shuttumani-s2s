#!/usr/bin/env python3
"""
Persistent asynchronous Edge TTS worker for shuttumani-s2s.

Protocol:
  Input  (stdin):  Newline-delimited JSON commands:
    {"id": "req-1", "cmd": "synthesize", "text": "...", "voice": "ml-IN-SobhanaNeural", "rate": "+0%", "pitch": "+0Hz", "volume": "+0%"}
    {"id": "req-1", "cmd": "cancel"}
    {"id": "req-2", "cmd": "ping"}
    {"id": "req-3", "cmd": "voices"}

  Output (stdout): Binary framed messages (zero base64, raw MP3 chunks):
    [1 byte type][4 byte big-endian id_len][4 byte big-endian payload_len][id utf8][payload bytes]
    type == 'J': UTF-8 JSON event (ready, start, done, error, cancelled, pong, voices)
    type == 'A': Raw MP3 audio bytes from edge_tts.Communicate.stream()

NOTE: Edge TTS is an unofficial Microsoft online service. Availability, latency,
and rate limits are not guaranteed by Microsoft.
"""

import asyncio
import json
import struct
import sys
import traceback
from typing import Dict

try:
    import edge_tts
except ImportError as exc:
    sys.stderr.write(f"edge_tts import failed: {exc}. Install with: pip install -r requirements.txt\n")
    sys.stderr.flush()
    sys.exit(2)


class FrameWriter:
    def __init__(self, stream):
        self._stream = stream
        self._lock = asyncio.Lock()

    async def write_frame(self, frame_type: bytes, req_id: str, payload: bytes) -> None:
        id_bytes = req_id.encode("utf-8")
        header = struct.pack(">cII", frame_type, len(id_bytes), len(payload))
        async with self._lock:
            self._stream.write(header)
            self._stream.write(id_bytes)
            if payload:
                self._stream.write(payload)
            self._stream.flush()

    async def write_json(self, req_id: str, obj: dict) -> None:
        data = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        await self.write_frame(b"J", req_id, data)

    async def write_audio(self, req_id: str, chunk: bytes) -> None:
        if chunk:
            await self.write_frame(b"A", req_id, chunk)


async def handle_synthesize(writer: FrameWriter, tasks: Dict[str, asyncio.Task], req: dict) -> None:
    req_id = str(req.get("id", ""))
    text = str(req.get("text", "")).strip()
    voice = str(req.get("voice", "ml-IN-SobhanaNeural") or "ml-IN-SobhanaNeural")
    rate = str(req.get("rate", "+0%") or "+0%")
    pitch = str(req.get("pitch", "+0Hz") or "+0Hz")
    volume = str(req.get("volume", "+0%") or "+0%")

    if not text:
        await writer.write_json(req_id, {"event": "error", "message": "empty text"})
        return

    await writer.write_json(req_id, {"event": "start", "voice": voice, "format": "mp3"})
    try:
        comm = edge_tts.Communicate(
            text=text,
            voice=voice,
            rate=rate,
            pitch=pitch,
            volume=volume,
        )
        total_bytes = 0
        async for chunk in comm.stream():
            if chunk.get("type") == "audio":
                data = chunk.get("data") or b""
                if data:
                    total_bytes += len(data)
                    await writer.write_audio(req_id, data)
        await writer.write_json(req_id, {"event": "done", "bytes": total_bytes})
    except asyncio.CancelledError:
        await writer.write_json(req_id, {"event": "cancelled"})
        raise
    except Exception as exc:
        sys.stderr.write(f"[edge-tts] synth error for {req_id}: {exc}\n")
        sys.stderr.flush()
        await writer.write_json(req_id, {"event": "error", "message": str(exc)})
    finally:
        tasks.pop(req_id, None)


async def handle_voices(writer: FrameWriter, req_id: str) -> None:
    try:
        voices = await edge_tts.list_voices()
        ml_voices = [
            {
                "name": v.get("ShortName", ""),
                "gender": v.get("Gender", ""),
                "locale": v.get("Locale", ""),
                "friendly_name": v.get("FriendlyName", ""),
            }
            for v in voices
            if str(v.get("Locale", "")).lower().startswith("ml-")
        ]
        await writer.write_json(req_id, {"event": "voices", "voices": ml_voices})
    except Exception as exc:
        await writer.write_json(req_id, {"event": "error", "message": str(exc)})


async def stdin_reader_loop(writer: FrameWriter) -> None:
    loop = asyncio.get_running_loop()
    tasks: Dict[str, asyncio.Task] = {}

    await writer.write_json("", {"event": "ready", "default_voice": "ml-IN-SobhanaNeural"})

    def readline_blocking() -> bytes:
        return sys.stdin.buffer.readline()

    while True:
        raw_line = await loop.run_in_executor(None, readline_blocking)
        if not raw_line:
            break
        line = raw_line.decode("utf-8", errors="replace").strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError as exc:
            await writer.write_json("", {"event": "error", "message": f"invalid json: {exc}"})
            continue

        cmd = str(req.get("cmd", "")).lower()
        req_id = str(req.get("id", ""))

        if cmd == "ping":
            await writer.write_json(req_id, {"event": "pong"})
        elif cmd == "cancel":
            t = tasks.pop(req_id, None)
            if t is not None and not t.done():
                t.cancel()
            else:
                await writer.write_json(req_id, {"event": "cancelled"})
        elif cmd == "voices":
            asyncio.create_task(handle_voices(writer, req_id))
        elif cmd == "synthesize":
            prev = tasks.pop(req_id, None)
            if prev is not None and not prev.done():
                prev.cancel()
            tasks[req_id] = asyncio.create_task(handle_synthesize(writer, tasks, req))
        elif cmd == "shutdown":
            break
        else:
            await writer.write_json(req_id, {"event": "error", "message": f"unknown cmd: {cmd}"})

    # Cancel remaining tasks cleanly
    for t in list(tasks.values()):
        t.cancel()
    if tasks:
        await asyncio.gather(*tasks.values(), return_exceptions=True)


def main() -> None:
    writer = FrameWriter(sys.stdout.buffer)
    try:
        asyncio.run(stdin_reader_loop(writer))
    except KeyboardInterrupt:
        pass
    except Exception:
        sys.stderr.write(traceback.format_exc() + "\n")
        sys.stderr.flush()
        sys.exit(1)


if __name__ == "__main__":
    main()
