#!/usr/bin/env bash
set -euo pipefail

# Install ASR Python runtime(s) on Debian 12 using uv-managed standalone CPython 3.12.
# Standalone Python 3.12 includes Python.h needed by vLLM / Triton JIT without touching system Python 3.11.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

INSTALL_DIR="${INSTALL_DIR:-/opt/live-transcribe}"
TORCH_INDEX_URL="${TORCH_INDEX_URL:-https://download.pytorch.org/whl/cu124}"
UV_INDEX_URL="${UV_INDEX_URL:-}"
TARGET="both"

usage() {
    cat <<'EOF'
Install SenseVoice Small, Qwen3-ASR (vLLM), and/or Cohere Transcribe 2 virtual environments via uv.

Usage:
  sudo ./install_asr.sh [sensevoice|qwen3|cohere|both|all]

Environment overrides:
  INSTALL_DIR      Target installation directory (default: /opt/live-transcribe)
  TORCH_INDEX_URL  PyTorch CUDA wheel index for SenseVoice/Cohere (default: https://download.pytorch.org/whl/cu124)
  UV_INDEX_URL     Optional PyPI mirror URL (e.g., https://pypi.tuna.tsinghua.edu.cn/simple)
EOF
}

if [[ $# -gt 0 ]]; then
    case "$1" in
        sensevoice|qwen3|cohere|both|all) TARGET="$1" ;;
        -h|--help) usage; exit 0 ;;
        *) echo "Unknown target: $1" >&2; usage >&2; exit 1 ;;
    esac
fi

if [[ "${EUID}" -eq 0 ]]; then
    apt-get update
    apt-get install -y --no-install-recommends \
        curl \
        ca-certificates \
        libsndfile1 \
        ffmpeg \
        sox
else
    for lib in ffmpeg sox curl; do
        if ! command -v "${lib}" >/dev/null 2>&1; then
            echo "[warn] '${lib}' not found; install curl ca-certificates libsndfile1 ffmpeg sox as root if needed."
        fi
    done
fi

find_uv() {
    if command -v uv >/dev/null 2>&1; then
        command -v uv
        return 0
    fi
    for cand in "${HOME}/.local/bin/uv" "/root/.local/bin/uv" "/usr/local/bin/uv"; do
        if [[ -x "${cand}" ]]; then
            echo "${cand}"
            return 0
        fi
    done
    return 1
}

if ! UV_BIN="$(find_uv)"; then
    echo "[info] Installing uv..."
    curl -LsSf https://astral.sh/uv/install.sh | sh
    UV_BIN="$(find_uv)"
fi

mkdir -p "${INSTALL_DIR}/venvs" "${INSTALL_DIR}/python"

# Keep uv-managed CPython inside INSTALL_DIR so non-root systemd services can read/execute Python 3.12 symlinks.
export UV_PYTHON_INSTALL_DIR="${INSTALL_DIR}/python"
echo "[info] Installing uv-managed CPython 3.12 into ${UV_PYTHON_INSTALL_DIR}..."
"${UV_BIN}" python install 3.12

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
    else
        echo "[error] Missing expected file: ${DEPLOY_DIR}/${asset}" >&2
        exit 1
    fi
done

uv_pip_extra=()
if [[ -n "${UV_INDEX_URL}" ]]; then
    uv_pip_extra+=(--index-url "${UV_INDEX_URL}")
fi

install_sensevoice() {
    local venv="${INSTALL_DIR}/venvs/sensevoice"
    echo "[info] Creating SenseVoice venv at ${venv}..."
    "${UV_BIN}" venv --clear --managed-python --python 3.12 "${venv}"
    "${UV_BIN}" pip install --python "${venv}/bin/python" --index-url "${TORCH_INDEX_URL}" torch
    "${UV_BIN}" pip install --python "${venv}/bin/python" "${uv_pip_extra[@]}" -r "${INSTALL_DIR}/requirements-asr.txt"
    echo "[ok] Verifying SenseVoice environment:"
    "${venv}/bin/python" -c "import torch, funasr, soundfile, modelscope; print('sensevoice ok | torch:', torch.__version__, '| cuda:', torch.cuda.is_available())"
}

install_qwen3() {
    local venv="${INSTALL_DIR}/venvs/qwen3-asr"
    echo "[info] Creating Qwen3-ASR (vLLM) venv at ${venv}..."
    "${UV_BIN}" venv --clear --managed-python --python 3.12 "${venv}"
    "${UV_BIN}" pip install --python "${venv}/bin/python" "${uv_pip_extra[@]}" "qwen-asr[vllm]==0.0.6" "onnxruntime>=1.19.0" "kaldi-native-fbank>=1.20.0" "huggingface-hub>=0.28.0"
    echo "[ok] Verifying Qwen3-ASR vLLM environment & Python.h:"
    "${venv}/bin/python" -c "import os, sysconfig, torch, vllm, qwen_asr, onnxruntime, kaldi_native_fbank; inc = os.path.join(sysconfig.get_path('include'), 'Python.h'); assert os.path.exists(inc), f'missing {inc}'; print('qwen3-asr ok | torch:', torch.__version__, '| vllm:', vllm.__version__, '| Python.h:', inc)"
}

install_cohere() {
    local venv="${INSTALL_DIR}/venvs/cohere-asr"
    echo "[info] Creating Cohere Transcribe 2 venv at ${venv}..."
    "${UV_BIN}" venv --clear --managed-python --python 3.12 "${venv}"
    "${UV_BIN}" pip install --python "${venv}/bin/python" --index-url "${TORCH_INDEX_URL}" torch
    "${UV_BIN}" pip install --python "${venv}/bin/python" "${uv_pip_extra[@]}" -r "${INSTALL_DIR}/requirements-cohere.txt"
    echo "[ok] Verifying Cohere Transcribe 2 environment:"
    "${venv}/bin/python" -c "import torch, transformers, soundfile, onnxruntime, kaldi_native_fbank; print('cohere-asr ok | torch:', torch.__version__, '| transformers:', transformers.__version__, '| cuda:', torch.cuda.is_available())"
}

case "${TARGET}" in
    sensevoice)
        install_sensevoice
        ;;
    qwen3)
        install_qwen3
        ;;
    cohere)
        install_cohere
        ;;
    both)
        install_sensevoice
        install_qwen3
        ;;
    all)
        install_sensevoice
        install_qwen3
        install_cohere
        ;;
esac

chmod -R a+rX "${INSTALL_DIR}"
echo "[done] ASR runtime installation complete under ${INSTALL_DIR}"
