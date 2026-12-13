#!/usr/bin/env bash
set -euo pipefail

# Build llama.cpp CUDA server natively on Debian 12 (GLIBC 2.36).
# Upstream prebuilt Ubuntu CUDA binaries link against GLIBC >= 2.38 and fail on Debian 12.

INSTALL_DIR="${INSTALL_DIR:-/opt/live-transcribe}"
CUDA_ARCH="${CUDA_ARCH:-89}" # 89 = RTX 4080 / 4060 Ti (Ada Lovelace)
LLAMA_CPP_REPO="${LLAMA_CPP_REPO:-https://github.com/ggml-org/llama.cpp.git}"
LLAMA_CPP_REF="${LLAMA_CPP_REF:-}"
BUILD_DIR="${BUILD_DIR:-/tmp/llama-cpp-build}"
INSTALL_DEPS=0

usage() {
    cat <<'EOF'
Build and install llama-server with CUDA support for Debian 12.

Usage:
  sudo ./install_llama_cpp.sh [--install-deps] [--install-dir DIR] [--cuda-arch ARCH] [--ref TAG]

Options:
  --install-deps      Install build-essential, cmake, git, pkg-config, libcurl4-openssl-dev via apt
  --install-dir DIR   Target prefix (default: /opt/live-transcribe)
  --cuda-arch ARCH    CUDA compute capability (default: 89 for RTX 4080; e.g. 86;89 or native)
  --ref TAG           Optional git tag/commit of llama.cpp to build
  -h, --help          Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --install-deps) INSTALL_DEPS=1; shift ;;
        --install-dir) INSTALL_DIR="$2"; shift 2 ;;
        --cuda-arch) CUDA_ARCH="$2"; shift 2 ;;
        --ref) LLAMA_CPP_REF="$2"; shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "Unknown argument: $1" >&2; usage >&2; exit 1 ;;
    esac
done

if [[ -d /usr/local/cuda/bin ]]; then
    export PATH="/usr/local/cuda/bin:${PATH}"
fi

if [[ "${INSTALL_DEPS}" -eq 1 ]]; then
    if [[ "${EUID}" -ne 0 ]]; then
        echo "[error] --install-deps requires root (run with sudo)." >&2
        exit 1
    fi
    apt-get update
    apt-get install -y --no-install-recommends \
        build-essential \
        cmake \
        git \
        pkg-config \
        libcurl4-openssl-dev
fi

for cmd in git cmake g++; do
    if ! command -v "${cmd}" >/dev/null 2>&1; then
        echo "[error] Missing required tool '${cmd}'. Re-run with --install-deps or apt install build-essential cmake git." >&2
        exit 1
    fi
done

if ! command -v nvcc >/dev/null 2>&1; then
    cat >&2 <<'EOF'
[error] nvcc not found in PATH or /usr/local/cuda/bin.
Please install the NVIDIA CUDA Toolkit on Debian 12 first, for example:
  - NVIDIA CUDA Debian 12 repo: cuda-toolkit-12-4 (or newer)
  - Or Debian bookworm non-free: sudo apt install -y nvidia-cuda-toolkit
Then confirm `nvcc --version` works and re-run this script.
EOF
    exit 1
fi

echo "[info] Building llama-server from ${LLAMA_CPP_REPO} (CUDA_ARCH=${CUDA_ARCH})..."
mkdir -p "${BUILD_DIR}"
if [[ -d "${BUILD_DIR}/src/.git" ]]; then
    git -C "${BUILD_DIR}/src" fetch --depth 1 origin ${LLAMA_CPP_REF:+"${LLAMA_CPP_REF}"}
    if [[ -n "${LLAMA_CPP_REF}" ]]; then
        git -C "${BUILD_DIR}/src" checkout --detach FETCH_HEAD
    else
        git -C "${BUILD_DIR}/src" reset --hard origin/HEAD || git -C "${BUILD_DIR}/src" pull --ff-only
    fi
else
    if [[ -n "${LLAMA_CPP_REF}" ]]; then
        git clone --depth 1 --branch "${LLAMA_CPP_REF}" "${LLAMA_CPP_REPO}" "${BUILD_DIR}/src"
    else
        git clone --depth 1 "${LLAMA_CPP_REPO}" "${BUILD_DIR}/src"
    fi
fi

cmake -S "${BUILD_DIR}/src" -B "${BUILD_DIR}/build" \
    -DCMAKE_BUILD_TYPE=Release \
    -DGGML_CUDA=ON \
    -DCMAKE_CUDA_ARCHITECTURES="${CUDA_ARCH}" \
    -DLLAMA_BUILD_TESTS=OFF \
    -DLLAMA_BUILD_EXAMPLES=OFF

cmake --build "${BUILD_DIR}/build" --config Release --target llama-server -j"$(nproc)"

DEST_BIN="${INSTALL_DIR}/llama-cpp/bin"
mkdir -p "${DEST_BIN}"
cp -a "${BUILD_DIR}/build/bin/llama-server" "${DEST_BIN}/llama-server"
shopt -s nullglob
so_files=("${BUILD_DIR}/build/bin/"*.so*)
if [[ ${#so_files[@]} -gt 0 ]]; then
    cp -a "${so_files[@]}" "${DEST_BIN}/"
fi
shopt -u nullglob
chmod -R a+rX "${INSTALL_DIR}/llama-cpp"

echo "[ok] Installed llama-server to ${DEST_BIN}:"
LD_LIBRARY_PATH="${DEST_BIN}" "${DEST_BIN}/llama-server" --version
