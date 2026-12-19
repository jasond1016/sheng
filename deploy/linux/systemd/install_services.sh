#!/usr/bin/env bash
set -euo pipefail

# Install and optionally enable/start systemd unit files for Live Transcribe on Debian 12.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

SERVICE_USER="live-transcribe"
INSTALL_DIR="/opt/live-transcribe"
DATA_DIR="/srv/live-transcribe"
ENABLE_PROFILE="none" # none | sensevoice | qwen3 | cohere
START_NOW=0

usage() {
    cat <<'EOF'
Install Live Transcribe systemd units on Debian 12.

Usage:
  sudo ./install_services.sh [options]

Options:
  --user NAME         System user to run services (default: live-transcribe)
  --install-dir DIR   Code/venv/llama-cpp prefix (default: /opt/live-transcribe)
  --data-dir DIR      Models & cache directory (default: /srv/live-transcribe)
  --enable PROFILE    Enable translate + chosen ASR service: none | sensevoice | qwen3 | cohere (default: none)
  --start             Start the enabled services immediately after daemon-reload
  -h, --help          Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --user) SERVICE_USER="$2"; shift 2 ;;
        --install-dir) INSTALL_DIR="$2"; shift 2 ;;
        --data-dir) DATA_DIR="$2"; shift 2 ;;
        --enable) ENABLE_PROFILE="$2"; shift 2 ;;
        --start) START_NOW=1; shift ;;
        -h|--help) usage; exit 0 ;;
        *) echo "Unknown argument: $1" >&2; usage >&2; exit 1 ;;
    esac
done

if [[ "${EUID}" -ne 0 ]]; then
    echo "[error] Please run as root (sudo $0 ...)." >&2
    exit 1
fi

case "${ENABLE_PROFILE}" in
    none|sensevoice|qwen3|cohere) ;;
    *) echo "[error] --enable must be one of: none, sensevoice, qwen3, cohere" >&2; exit 1 ;;
esac

mkdir -p "${INSTALL_DIR}" "${DATA_DIR}/models" "${DATA_DIR}/cache/huggingface" "${DATA_DIR}/cache/modelscope"

if ! id -u "${SERVICE_USER}" >/dev/null 2>&1; then
    echo "[info] Creating system user '${SERVICE_USER}'..."
    useradd --system --no-create-home --home-dir "${DATA_DIR}" --shell /usr/sbin/nologin "${SERVICE_USER}"
fi

for grp in video render; do
    if getent group "${grp}" >/dev/null 2>&1; then
        usermod -aG "${grp}" "${SERVICE_USER}" || true
    fi
done

for asset in \
    sensevoice_server.py \
    qwen3_asr_server.py \
    cohere_asr_server.py \
    firered_vad.py \
    firered_vad_server.py \
    requirements-asr.txt \
    requirements-cohere.txt \
    requirements-vad.txt
do
    if [[ -f "${DEPLOY_DIR}/${asset}" ]]; then
        cp -f "${DEPLOY_DIR}/${asset}" "${INSTALL_DIR}/${asset}"
    fi
done

chown -R "${SERVICE_USER}:${SERVICE_USER}" "${DATA_DIR}"
chmod -R a+rX "${INSTALL_DIR}"

ENV_DEST="/etc/live-transcribe.env"
if [[ ! -f "${ENV_DEST}" ]]; then
    cp "${SCRIPT_DIR}/env.example" "${ENV_DEST}"
    if [[ "${DATA_DIR}" != "/srv/live-transcribe" ]]; then
        sed -i "s|/srv/live-transcribe|${DATA_DIR}|g" "${ENV_DEST}"
    fi
    echo "[info] Created ${ENV_DEST}"
else
    echo "[info] Keeping existing ${ENV_DEST}"
fi
chown "root:${SERVICE_USER}" "${ENV_DEST}"
chmod 640 "${ENV_DEST}"

esc_sed() {
    printf '%s' "$1" | sed -e 's/[&|\\]/\\&/g'
}

USER_ESC="$(esc_sed "${SERVICE_USER}")"
DIR_ESC="$(esc_sed "${INSTALL_DIR}")"

for unit in \
    live-transcribe-translate.service \
    live-transcribe-sensevoice.service \
    live-transcribe-qwen3-asr.service \
    live-transcribe-cohere-asr.service
do
    sed -e "s|__SERVICE_USER__|${USER_ESC}|g" \
        -e "s|__INSTALL_DIR__|${DIR_ESC}|g" \
        "${SCRIPT_DIR}/${unit}" > "/etc/systemd/system/${unit}"
    chmod 644 "/etc/systemd/system/${unit}"
    echo "[ok] Installed /etc/systemd/system/${unit}"
done

systemctl daemon-reload

if [[ "${ENABLE_PROFILE}" == "sensevoice" ]]; then
    systemctl disable live-transcribe-qwen3-asr.service live-transcribe-cohere-asr.service >/dev/null 2>&1 || true
    systemctl enable live-transcribe-translate.service live-transcribe-sensevoice.service
    if [[ "${START_NOW}" -eq 1 ]]; then
        systemctl stop live-transcribe-qwen3-asr.service live-transcribe-cohere-asr.service >/dev/null 2>&1 || true
        systemctl restart live-transcribe-translate.service live-transcribe-sensevoice.service
    fi
elif [[ "${ENABLE_PROFILE}" == "qwen3" ]]; then
    systemctl disable live-transcribe-sensevoice.service live-transcribe-cohere-asr.service >/dev/null 2>&1 || true
    systemctl enable live-transcribe-translate.service live-transcribe-qwen3-asr.service
    if [[ "${START_NOW}" -eq 1 ]]; then
        systemctl stop live-transcribe-sensevoice.service live-transcribe-cohere-asr.service >/dev/null 2>&1 || true
        systemctl restart live-transcribe-translate.service live-transcribe-qwen3-asr.service
    fi
elif [[ "${ENABLE_PROFILE}" == "cohere" ]]; then
    systemctl disable live-transcribe-sensevoice.service live-transcribe-qwen3-asr.service >/dev/null 2>&1 || true
    systemctl enable live-transcribe-translate.service live-transcribe-cohere-asr.service
    if [[ "${START_NOW}" -eq 1 ]]; then
        systemctl stop live-transcribe-sensevoice.service live-transcribe-qwen3-asr.service >/dev/null 2>&1 || true
        systemctl restart live-transcribe-translate.service live-transcribe-cohere-asr.service
    fi
fi

cat <<EOF

[done] systemd units installed.
Config file: ${ENV_DEST}

Common commands:
  # Check / edit ports, model paths, or parallel slots:
  sudo nano ${ENV_DEST}

  # Option A: SenseVoice Small + Index-Translate-2B
  sudo systemctl enable --now live-transcribe-translate live-transcribe-sensevoice

  # Option B: Qwen3-ASR-1.7B (vLLM) + Index-Translate-2B
  sudo systemctl stop live-transcribe-sensevoice live-transcribe-cohere-asr 2>/dev/null || true
  sudo systemctl enable --now live-transcribe-translate live-transcribe-qwen3-asr

  # Option C: Cohere Transcribe 2 + Index-Translate-2B
  sudo systemctl stop live-transcribe-sensevoice live-transcribe-qwen3-asr 2>/dev/null || true
  sudo systemctl enable --now live-transcribe-translate live-transcribe-cohere-asr

  # Follow logs:
  journalctl -u live-transcribe-translate -u live-transcribe-cohere-asr -f
EOF
