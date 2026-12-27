# Optional container build. Native Ubuntu 24.04 + systemd deployment is preferred
# for lower memory overhead on 2 vCPU / 4 GB RAM VMs.
FROM golang:1.24-bookworm AS builder
RUN apt-get update && apt-get install -y --no-install-recommends pkg-config libopus-dev gcc && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /shuttumani-s2s ./cmd/server

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates ffmpeg libopus0 python3 python3-venv python3-pip \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=builder /shuttumani-s2s /app/shuttumani-s2s
COPY workers/ /app/workers/
COPY config.yaml /app/config.yaml
RUN python3 -m venv /app/venv \
    && /app/venv/bin/pip install --no-cache-dir -r /app/workers/edge-tts/requirements.txt -r /app/workers/sherpa-stt/requirements.txt
ENV SHUTTUMANI_STT_PYTHON=/app/venv/bin/python \
    SHUTTUMANI_TTS_PYTHON=/app/venv/bin/python
EXPOSE 8080
ENTRYPOINT ["/app/shuttumani-s2s", "-config", "/app/config.yaml"]
