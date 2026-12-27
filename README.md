# shuttumani-s2s

Self-hosted, CPU-only, low-memory Malayalam Speech-to-Speech (S2S) API server written in Go, designed for an **Ubuntu 24.04 VM with 2 vCPU and 4 GB RAM**.

---

## Architecture

```
                         ┌────────────────────────────┐
   External Client  ◄──► │  Go HTTP + WebSocket API   │
   (REST / WS)           │  (Auth, Rate Limit, S2S)   │
                         └─────────────┬──────────────┘
                                       │
          ┌────────────────────────────┼────────────────────────────┐
          ▼                            ▼                            ▼
┌───────────────────┐      ┌──────────────────────┐      ┌───────────────────┐
│ Persistent Python │      │ Persistent llama.cpp │      │ Persistent Python │
│ sherpa-onnx worker│      │ llama-server         │      │ edge-tts worker   │
│ - IndicConformer  │      │ - Qwen3 0.6B Q4_K_M  │      │ - ml-IN-Sobhana   │
│   Malayalam INT8  │      │ - Thinking disabled  │      │ - Raw MP3 stream  │
│ - Silero VAD      │      │ - SSE streaming      │      │ - Cancel/backoff  │
└───────────────────┘      └──────────────────────┘      └─────────┬─────────┘
                                                                   │
                                                            FFmpeg MP3 → PCM
                                                                   │
                                                          libopus (30 kbps, 20 ms)
                                                                   │
                                                          Binary WS audio frames
```

### Real-Time Pipeline
```
INCOMING AUDIO (binary WS frames: PCM S16LE / float32, mono/stereo, 8/16/24/48 kHz)
  → PCM normalization (16 kHz mono float32)
  → Bounded Ring Buffer
  → Silero VAD (speech start / stop endpointing + barge-in cancel)
  → Malayalam IndicConformer INT8 STT (persistent sherpa-onnx worker)
  → Per-session Conversation Manager (Meera persona, bounded history)
  → Qwen3-0.6B-Q4_K_M (persistent llama-server SSE stream)
  → Malayalam-aware Sentence Segmenter (first sentence dispatches immediately)
  → Concurrent Edge TTS prefetch (strictly ordered delivery)
  → Streaming FFmpeg MP3 → PCM S16LE (no temp files)
  → libopus Encoder (CGO, default 30 kbps, 20 ms frames)
  → Binary WebSocket frames back to client
```

---

## Important Note on Edge TTS

Microsoft Edge TTS (`ml-IN-SobhanaNeural`) is an **unofficial online service**. Availability, latency, and rate limits are not guaranteed by Microsoft. The worker implements timeouts, cancellation, stale-chunk dropping, and bounded retries with exponential backoff.

---

## Installation (Native Ubuntu 24.04)

Docker is not required. Native installation minimizes memory overhead:

```bash
chmod +x scripts/*.sh scripts/*.py workers/*/*.py
bash scripts/install_ubuntu.sh
```

Or build manually on a machine with Go, GCC, `pkg-config`, `libopus-dev`, and `ffmpeg`:

```bash
make build
```

---

## Model Download

Download the verified CPU-optimized models:

```bash
bash scripts/download_models.sh /opt/shuttumani-s2s/models
```

This downloads:
- **Silero VAD**: `https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx`
- **Qwen3 0.6B GGUF Q4_K_M**: `https://huggingface.co/unsloth/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q4_K_M.gguf`
- **Malayalam IndicConformer INT8 (`sherpa-onnx`)**: `akm9191/sherpa-onnx-indicconformer-ml-int8` (`model.int8.onnx`, `tokens.txt`)

You also need `llama-server` from [llama.cpp](https://github.com/ggml-org/llama.cpp) installed at `/usr/local/bin/llama-server` (built with CPU support only).

---

## Configuration & Authentication

1. Copy `.env.example` to `.env` and set a strong random API key:
   ```bash
   SHUTTUMANI_API_KEYS=your-strong-random-api-key
   ```
2. Review `config.yaml`:
   - `audio.opus_bitrate`: default `30000` (30 kbps)
   - `audio.opus_frame_duration_ms`: default `20` (20 ms)
   - `vad.mode`: `silero` (or `energy` lightweight fallback for testing without ONNX models)
   - `stt.max_concurrent` / `llm.max_concurrent`: `1` (prevents CPU/RAM exhaustion on 2 vCPU / 4 GB)
   - `llm.disable_thinking`: `true` (sends `chat_template_kwargs.enable_thinking = false` to Qwen3)

All API endpoints (except `/health` and `/ready`) require:
```
Authorization: Bearer YOUR_API_KEY
```
Keys are compared in constant time using `crypto/subtle.ConstantTimeCompare` and never logged.

---

## REST API Examples

### Health & Readiness
```bash
curl http://127.0.0.1:8080/health
curl http://127.0.0.1:8080/ready
```

### List Models & Voices
```bash
curl -H "Authorization: Bearer $API_KEY" http://127.0.0.1:8080/v1/models
curl -H "Authorization: Bearer $API_KEY" http://127.0.0.1:8080/v1/voices
```

### Speech-to-Text (`POST /v1/audio/transcriptions`)
```bash
curl -X POST http://127.0.0.1:8080/v1/audio/transcriptions \
  -H "Authorization: Bearer $API_KEY" \
  -F "file=@sample_malayalam.wav"
```

### Chat Completions (`POST /v1/chat/completions`)
```bash
# Streaming SSE
curl -N -X POST http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "messages": [{"role": "user", "content": "ഹായ് മീര, എങ്ങനെയുണ്ട്?"}],
    "stream": true
  }'
```

### Streaming Text-to-Speech (`POST /v1/audio/speech`)
Supports `mp3`, `wav`, `pcm`, and `opus` (2-byte big-endian length-prefixed Opus packets):
```bash
# MP3 streaming (no full-file buffering)
curl -X POST http://127.0.0.1:8080/v1/audio/speech \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"input":"ഹലോ! ഞാൻ മീരയാണ്.","voice":"ml-IN-SobhanaNeural","response_format":"mp3"}' \
  --output out.mp3

# Streaming WAV
curl -X POST http://127.0.0.1:8080/v1/audio/speech \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"input":"നമസ്കാരം, സുഖമാണോ?","response_format":"wav","sample_rate":24000}' \
  --output out.wav

# Raw PCM S16LE
curl -X POST http://127.0.0.1:8080/v1/audio/speech \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"input":"നമസ്കാരം!","response_format":"pcm","sample_rate":16000}' \
  --output out.pcm
```

### Monitoring (`GET /metrics`)
```bash
curl -H "Authorization: Bearer $API_KEY" http://127.0.0.1:8080/metrics
```
Returns uptime, active sessions, queue sizes, Go memory stats, and observed latency histograms (`stt`, `llm_first_token`, `tts_first_audio`, `total_first_audio`).

---

## Real-Time WebSocket Protocol (`WS /v1/realtime`)

- **Authentication**: `Authorization: Bearer YOUR_API_KEY` header on upgrade (optional `?api_key=` when `auth.allow_query_key_ws: true`).
- **Control Events**: JSON text frames.
- **Audio Frames**: **Binary frames** (never base64 JSON).

### Client → Server Events
| Type | Frame | Description |
|---|---|---|
| *(raw PCM bytes)* | Binary | Incoming audio (`input_format`, `input_sample_rate`, `input_channels`) |
| `session.update` | JSON | Negotiate audio formats, sample rate, Opus bitrate, voice, system prompt, speaker ID, barge-in |
| `input_audio.commit` | JSON | Force-flush buffered speech into STT → LLM → TTS |
| `conversation.item.created` | JSON | Inject a text message directly (`{"type":"conversation.item.created","text":"..."}`) |
| `response.cancel` | JSON | Immediately abort active LLM/TTS generation |
| `conversation.reset` | JSON | Clear conversation history and audio buffers |
| `response.playback.completed` | JSON | Acknowledge client playback completion |

### Server → Client Events
| Type | Frame | Description |
|---|---|---|
| `session.created` | JSON | Initial session ID and negotiated defaults |
| `session.updated` | JSON | Confirmed updated settings |
| `input_audio.speech_started` | JSON | VAD detected speech start |
| `input_audio.speech_stopped` | JSON | VAD endpointed utterance |
| `conversation.item.created` | JSON | Malayalam STT transcription |
| `response.created` | JSON | New response started (`response_id`) |
| `response.text.delta` | JSON | Streaming Qwen3 token |
| `response.text.done` | JSON | Complete assistant reply text |
| *(encoded audio bytes)* | Binary | Streaming audio chunks (Opus packet / PCM S16LE / MP3) |
| `response.audio.done` | JSON | End of response audio stream |
| `response.cancelled` | JSON | Cancelled due to `barge_in` or `client_cancel` |
| `error` | JSON | Safe structured error message |

---

## Client Examples

### Python WebSocket Client
```python
import asyncio, json, websockets

async def main():
    uri = "ws://127.0.0.1:8080/v1/realtime"
    headers = {"Authorization": "Bearer YOUR_API_KEY"}
    async with websockets.connect(uri, additional_headers=headers) as ws:
        print("Connected:", await ws.recv())
        await ws.send(json.dumps({
            "type": "session.update",
            "session": {
                "output_format": "mp3",
                "voice": "ml-IN-SobhanaNeural",
            }
        }))
        print("Updated:", await ws.recv())
        await ws.send(json.dumps({
            "type": "conversation.item.created",
            "text": "ഹായ് മീര!"
        }))
        with open("reply.mp3", "wb") as f:
            async for msg in ws:
                if isinstance(msg, bytes):
                    f.write(msg)
                else:
                    ev = json.loads(msg)
                    print(ev)
                    if ev.get("type") == "response.audio.done":
                        break

asyncio.run(main())
```

### Go WebSocket Client
```go
package main

import (
	"fmt"
	"net/http"
	"github.com/gorilla/websocket"
)

func main() {
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer YOUR_API_KEY")
	conn, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/v1/realtime", hdr)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	_, msg, _ := conn.ReadMessage()
	fmt.Println("Created:", string(msg))
	_ = conn.WriteJSON(map[string]any{
		"type": "conversation.item.created",
		"text": "ഹായ് മീര!",
	})
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if mt == websocket.BinaryMessage {
			fmt.Printf("Received %d audio bytes\n", len(data))
		} else {
			fmt.Println("Event:", string(data))
		}
	}
}
```

---

## Benchmarking

Measure actual latency against your running server (no invented numbers):

```bash
python3 scripts/benchmark.py --url http://127.0.0.1:8080 --api-key "$API_KEY" --format mp3
```

---

## Deployment: systemd, Firewall & Caddy HTTPS

### systemd Management
```bash
sudo systemctl enable --now llama-server shuttumani-s2s
sudo systemctl status llama-server shuttumani-s2s
sudo journalctl -u shuttumani-s2s -f
sudo systemctl restart shuttumani-s2s
```

### Firewall (UFW)
```bash
sudo ufw allow OpenSSH
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw enable
```
Do **not** expose port `8080` or `8081` publicly; keep them bound to localhost behind Caddy.

### Reverse Proxy (Caddy)
Copy `deployments/caddy/Caddyfile` to `/etc/caddy/Caddyfile`, replace `voice.example.com` with your domain, and reload:
```bash
sudo systemctl reload caddy
```
`flush_interval -1` ensures SSE, streaming audio, and WebSockets are never buffered.

---

## Troubleshooting

- **`/ready` returns 503**: Check which component is `false` in the JSON body (`stt`, `llm`, or `tts`) and inspect `journalctl -u shuttumani-s2s` and `journalctl -u llama-server`.
- **Edge TTS timeout or disconnect**: Verify outbound HTTPS access to Microsoft Edge TTS endpoints. Remember Edge TTS is unofficial and can rate-limit temporarily.
- **High memory on 4 GB RAM**: Ensure `stt.max_concurrent: 1`, `llm.max_concurrent: 1`, `llm.context_size: 2048`, and add a 2 GB swap file on Ubuntu if needed.
- **Opus build error**: Install `libopus-dev` and `pkg-config`, and build with `CGO_ENABLED=1`.
