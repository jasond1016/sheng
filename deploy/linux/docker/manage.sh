#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="${SCRIPT_DIR}/.env"
ENV_EXAMPLE="${SCRIPT_DIR}/.env.example"

compose() {
    docker compose --project-directory "${SCRIPT_DIR}" -f "${SCRIPT_DIR}/docker-compose.yml" "$@"
}

load_env() {
    if [[ -f "${ENV_FILE}" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "${ENV_FILE}"
        set +a
    elif [[ -f "${ENV_EXAMPLE}" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "${ENV_EXAMPLE}"
        set +a
    fi
}

ensure_dirs() {
    local models_dir="${MODELS_DIR:-/srv/live-transcribe/models}"
    local cache_dir="${CACHE_DIR:-/srv/live-transcribe/cache}"
    mkdir -p "${models_dir}" "${cache_dir}/modelscope" "${cache_dir}/huggingface"
}

cmd_init() {
    if [[ ! -f "${ENV_FILE}" ]]; then
        cp "${ENV_EXAMPLE}" "${ENV_FILE}"
        echo "[init] Created ${ENV_FILE} from .env.example"
    else
        echo "[init] Keeping existing ${ENV_FILE}"
    fi
    load_env
    ensure_dirs
    local models_dir="${MODELS_DIR:-/srv/live-transcribe/models}"
    local model_file="${TRANSLATE_MODEL_FILE:-Index-Translate-2B.Q4_K_M.gguf}"
    echo "[init] Directories ready:"
    echo "  MODELS_DIR=${models_dir}"
    echo "  CACHE_DIR=${CACHE_DIR:-/srv/live-transcribe/cache}"
    if [[ ! -f "${models_dir}/${model_file}" ]]; then
        echo "[warn] Translation GGUF not found: ${models_dir}/${model_file}"
        echo "       Copy Index-Translate-2B.Q4_K_M.gguf (or Q8_0 / Hy-MT3-1.8B-Q8_0.gguf) there before starting translate."
    fi
}

cmd_up() {
    local target="${1:-sensevoice}"
    if [[ ! -f "${ENV_FILE}" ]]; then
        cmd_init
    else
        load_env
        ensure_dirs
    fi

    local models_dir="${MODELS_DIR:-/srv/live-transcribe/models}"
    local model_file="${TRANSLATE_MODEL_FILE:-Index-Translate-2B.Q4_K_M.gguf}"
    if [[ ! -f "${models_dir}/${model_file}" ]]; then
        echo "[warn] Translation GGUF not found at ${models_dir}/${model_file}"
        echo "       Place Index-Translate-2B.Q4_K_M.gguf (or Q8_0 / Hy-MT3-1.8B-Q8_0.gguf) in ${models_dir} or update TRANSLATE_MODEL_FILE in .env"
    fi

    case "${target}" in
        sensevoice)
            # Stop competing ASR containers first to avoid dual-model VRAM contention.
            compose --profile qwen3 rm -sf qwen3-asr >/dev/null 2>&1 || true
            compose --profile cohere rm -sf cohere-asr >/dev/null 2>&1 || true
            compose --profile sensevoice up -d --build
            ;;
        qwen3|qwen3-asr)
            compose --profile sensevoice rm -sf sensevoice >/dev/null 2>&1 || true
            compose --profile cohere rm -sf cohere-asr >/dev/null 2>&1 || true
            compose --profile qwen3 up -d --build
            ;;
        cohere|cohere-asr)
            compose --profile sensevoice rm -sf sensevoice >/dev/null 2>&1 || true
            compose --profile qwen3 rm -sf qwen3-asr >/dev/null 2>&1 || true
            compose --profile cohere up -d --build
            ;;
        translate)
            compose up -d translate
            ;;
        *)
            echo "Usage: $0 up [sensevoice|qwen3|cohere|translate]" >&2
            exit 1
            ;;
    esac
    cmd_status
}

cmd_down() {
    compose --profile sensevoice --profile qwen3 --profile cohere down
}

cmd_status() {
    compose --profile sensevoice --profile qwen3 --profile cohere ps
    if command -v nvidia-smi >/dev/null 2>&1; then
        echo ""
        nvidia-smi --query-gpu=name,memory.used,memory.total,utilization.gpu --format=csv,noheader || true
    fi
}

cmd_logs() {
    compose --profile sensevoice --profile qwen3 --profile cohere logs -f --tail=100 "$@"
}

probe_url() {
    local name="$1"
    local url="$2"
    if ! command -v curl >/dev/null 2>&1; then
        echo "[err] curl is required for health checks" >&2
        return 1
    fi
    local out
    if out="$(curl -fsS --max-time 3 "${url}" 2>/dev/null)"; then
        printf "  %-14s OK      %s -> %s\n" "${name}" "${url}" "${out}"
    else
        printf "  %-14s OFFLINE %s\n" "${name}" "${url}"
    fi
}

cmd_health() {
    load_env
    echo "Checking service health endpoints:"
    probe_url "translate" "http://127.0.0.1:${TRANSLATE_PORT:-8080}/health"
    probe_url "sensevoice" "http://127.0.0.1:${SENSEVOICE_PORT:-50000}/health"
    probe_url "qwen3-asr" "http://127.0.0.1:${QWEN3_PORT:-8000}/health"
    probe_url "cohere-asr" "http://127.0.0.1:${COHERE_PORT:-8001}/health"
}

cmd_help() {
    cat <<'EOF'
Live Transcribe Docker Compose Manager (Debian 12 + NVIDIA CUDA)

Usage:
  ./manage.sh init                        Create .env and host model/cache directories
  ./manage.sh up [sensevoice|qwen3|cohere|translate]
                                          Start translate + selected ASR profile (default: sensevoice)
  ./manage.sh down                        Stop all services
  ./manage.sh status                      Show container status and GPU VRAM usage
  ./manage.sh logs [service...]           Follow logs (e.g., logs translate cohere-asr)
  ./manage.sh health                      Probe /health endpoints on localhost
  ./manage.sh help                        Show this help
EOF
}

action="${1:-help}"
if [[ $# -gt 0 ]]; then
    shift
fi

case "${action}" in
    init) cmd_init "$@" ;;
    up) cmd_up "$@" ;;
    down) cmd_down "$@" ;;
    status) cmd_status "$@" ;;
    logs) cmd_logs "$@" ;;
    health) cmd_health "$@" ;;
    help|-h|--help) cmd_help ;;
    *)
        echo "Unknown command: ${action}" >&2
        cmd_help >&2
        exit 1
        ;;
esac
