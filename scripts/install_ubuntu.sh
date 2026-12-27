#!/usr/bin/env bash
set -euo pipefail

# Native Ubuntu 24.04 installer for shuttumani-s2s (2 vCPU / 4 GB RAM).
# Does not require Docker.

INSTALL_DIR="/opt/shuttumani-s2s"
APP_USER="shuttumani"

echo "==> Installing system dependencies..."
sudo apt-get update
sudo apt-get install -y --no-install-recommends \
  build-essential pkg-config cmake git curl ca-certificates \
  ffmpeg libopus-dev python3 python3-venv python3-pip \
  logrotate ufw

echo "==> Creating service user (${APP_USER})..."
if ! id "${APP_USER}" &>/dev/null; then
  sudo useradd --system --home "${INSTALL_DIR}" --shell /usr/sbin/nologin "${APP_USER}"
fi

echo "==> Setting up ${INSTALL_DIR}..."
sudo mkdir -p "${INSTALL_DIR}"/{bin,models,logs}
sudo cp -r . "${INSTALL_DIR}/src"
sudo chown -R "${APP_USER}:${APP_USER}" "${INSTALL_DIR}"

echo "==> Creating Python virtual environment for Edge TTS and sherpa-onnx..."
sudo -u "${APP_USER}" python3 -m venv "${INSTALL_DIR}/venv"
sudo -u "${APP_USER}" "${INSTALL_DIR}/venv/bin/pip" install --upgrade pip
sudo -u "${APP_USER}" "${INSTALL_DIR}/venv/bin/pip" install -r "${INSTALL_DIR}/src/workers/edge-tts/requirements.txt"
sudo -u "${APP_USER}" "${INSTALL_DIR}/venv/bin/pip" install -r "${INSTALL_DIR}/src/workers/sherpa-stt/requirements.txt"

echo "==> Building shuttumani-s2s Go binary (CGO + libopus enabled)..."
cd "${INSTALL_DIR}/src"
sudo -u "${APP_USER}" env CGO_ENABLED=1 go build -o "${INSTALL_DIR}/bin/shuttumani-s2s" ./cmd/server

echo "==> Copying default config if missing..."
if [ ! -f "${INSTALL_DIR}/config.yaml" ]; then
  sudo -u "${APP_USER}" cp "${INSTALL_DIR}/src/config.yaml" "${INSTALL_DIR}/config.yaml"
fi
if [ ! -f "${INSTALL_DIR}/.env" ]; then
  sudo -u "${APP_USER}" cp "${INSTALL_DIR}/src/.env.example" "${INSTALL_DIR}/.env"
  sudo chmod 600 "${INSTALL_DIR}/.env"
fi

echo "==> Installing systemd services and logrotate..."
sudo cp "${INSTALL_DIR}/src/deployments/systemd/llama-server.service" /etc/systemd/system/
sudo cp "${INSTALL_DIR}/src/deployments/systemd/shuttumani-s2s.service" /etc/systemd/system/
sudo cp "${INSTALL_DIR}/src/deployments/logrotate/shuttumani-s2s" /etc/logrotate.d/shuttumani-s2s
sudo systemctl daemon-reload

echo ""
echo "Installation complete!"
echo "Next steps:"
echo "  1. Download models:   sudo -u ${APP_USER} bash ${INSTALL_DIR}/src/scripts/download_models.sh ${INSTALL_DIR}/models"
echo "  2. Edit secrets:      sudo nano ${INSTALL_DIR}/.env"
echo "  3. Enable services:   sudo systemctl enable --now llama-server shuttumani-s2s"
echo "  4. Verify health:     bash ${INSTALL_DIR}/src/scripts/verify_health.sh"
