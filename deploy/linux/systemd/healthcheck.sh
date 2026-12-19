#!/usr/bin/env bash
set -euo pipefail

ENV_FILE="${ENV_FILE:-/etc/live-transcribe.env}"
if [[ -r "${ENV_FILE}" ]]; then
    set -a
    # shellcheck disable=SC1090
    source "${ENV_FILE}"
    set +a
fi

TRANSLATE_PORT="${TRANSLATE_PORT:-8080}"
SENSEVOICE_PORT="${SENSEVOICE_PORT:-50000}"
QWEN3_PORT="${QWEN3_PORT:-8000}"
COHERE_PORT="${COHERE_PORT:-8001}"

echo "=== GPU Status ==="
if command -v nvidia-smi >/dev/null 2>&1; then
    nvidia-smi --query-gpu=name,memory.used,memory.total,utilization.gpu --format=csv,noheader || true
else
    echo "nvidia-smi not found"
fi

echo ""
echo "=== systemd Units ==="
if command -v systemctl >/dev/null 2>&1; then
    for unit in \
        live-transcribe-translate.service \
        live-transcribe-sensevoice.service \
        live-transcribe-qwen3-asr.service \
        live-transcribe-cohere-asr.service
    do
        state="$(systemctl is-active "${unit}" 2>/dev/null || true)"
        printf "  %-38s %s\n" "${unit}" "${state:-inactive}"
    done
else
    echo "systemctl not found"
fi

echo ""
echo "=== HTTP Health Endpoints ==="
probe() {
    local name="$1"
    local url="$2"
    if ! command -v curl >/dev/null 2>&1; then
        echo "  curl not installed"
        return 0
    fi
    local out
    if out="$(curl -fsS --max-time 3 "${url}" 2>/dev/null)"; then
        printf "  %-14s OK      %s -> %s\n" "${name}" "${url}" "${out}"
    else
        printf "  %-14s OFFLINE %s\n" "${name}" "${url}"
    fi
}

probe "translate" "http://127.0.0.1:${TRANSLATE_PORT}/health"
probe "sensevoice" "http://127.0.0.1:${SENSEVOICE_PORT}/health"
probe "qwen3-asr" "http://127.0.0.1:${QWEN3_PORT}/health"
probe "cohere-asr" "http://127.0.0.1:${COHERE_PORT}/health"
