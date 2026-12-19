# Debian 12 + RTX 4080 16GB 服务器部署指南

本目录为 **拾声 (Sheng Live) / 落字 (Sheng Key)** 提供两套面向 **Debian 12 (Bookworm) + RTX 4080 16GB** 的完整服务端部署方案（均复用上层的 [`sensevoice_server.py`](../sensevoice_server.py)、[`qwen3_asr_server.py`](../qwen3_asr_server.py)、[`cohere_asr_server.py`](../cohere_asr_server.py) 与共享 [`firered_vad.py`](../firered_vad.py)）：

- **方案 A：[`docker/`](docker/)（推荐）** —— 基于 `Docker Compose`，翻译直接使用官方 `ghcr.io/ggml-org/llama.cpp:server-cuda`，ASR 使用 `--profile sensevoice` / `--profile qwen3` / `--profile cohere` 一键切换，彻底避开宿主机 `GLIBC` 与 Python 版本差异。
- **方案 B：[`systemd/`](systemd/)** —— 宿主机直装方案，使用源码编译的 CUDA 版 `llama-server` + `uv` 托管独立 Python 3.12 环境 + `systemd` 守护进程。

> [!IMPORTANT]
> **两个专门针对 Debian 12 的坑已提前绕开：**
> 1. **GLIBC 2.36 兼容**：Debian 12 自带 `GLIBC 2.36`，而 `llama.cpp` GitHub Release 预编译 Linux CUDA 包链接了 `GLIBC >= 2.38` 会直接报错。因此 Docker 方案用官方容器镜像，宿主机方案 [`install_llama_cpp.sh`](systemd/install_llama_cpp.sh) 自动针对 RTX 4080（`SM 89`）原生编译 `llama-server`。
> 2. **Triton `Python.h` 依赖**：Debian 12 系统 Python 为 3.11 且默认不含开发头文件。[`install_asr.sh`](systemd/install_asr.sh) 会通过 `uv` 将自带头文件的独立 `CPython 3.12` 安装到 `/opt/live-transcribe/python`，避免 `/root` 目录权限问题与 `vLLM`/Triton JIT 编译失败。

---

## 一、RTX 4080 16GB 显存规划与组合建议

无桌面 Linux 服务器几乎可用满 `16 GB` 显存，且 RTX 4080 显存带宽高，以下组合均可稳定同卡运行：

| 组合 | 预估显存占用 | 特点与适用场景 |
| :--- | :--- | :--- |
| **SenseVoice Small + Index-Translate-2B (`Q4_K_M`/`Q8_0`, `-np 8`)** | `~4.0–5.0 GB / 16 GB` | 多人并发最稳、启动秒级、抗高峰强；显存还富余超过 10 GB，翻译也可换成 **`Index-Translate-9B-GGUF` (`Q4_K_M`)** |
| **Cohere Transcribe 2 (2B) + Index-Translate-2B/9B (`Q4_K_M`, `-np 8`)** | `~6.5–11.5 GB / 16 GB` | 2026-12 新推荐：中/日/英/韩高准度且支持 `clean` 去口癖模式，解码比 Qwen3-ASR 更快更省显存；配合内嵌 FireRedVAD（CPU ONNX）抗噪极佳 |
| **Qwen3-ASR-1.7B (`vLLM`) + Index-Translate-2B (`Q4_K_M`/`Q8_0`, `-np 8`)** | `~11.5–12.5 GB / 16 GB` | 长句、粤语/22 方言与中英日混说准确率高，4080 + 原生 Linux `vLLM` 下单句通常仅需百毫秒级（`gpu_memory_utilization=0.55` 约占 `8.8 GB`，给 `llama-server` 留足 `~7 GB`） |

> [!TIP]
> **同卡互斥提醒**：`SenseVoice Small`、`Qwen3-ASR-1.7B` 与 `Cohere Transcribe 2` 同一时间建议只运行其中一个 ASR 服务，避免多 ASR 抢占显存；配套脚本中的 `manage.sh up` 与 `install_services.sh --enable` 已自动处理互斥停服。所有 ASR 服务默认内嵌 CPU 版 **FireRedVAD**，无需额外 GPU 显存即可提供预过滤与 `/ws/vad` 流式接口。

---

## 二、准备模型权重（推荐直接复用 Windows 本机文件）

默认目录约定为 **`/srv/live-transcribe/models`**，在服务器上先建好目录：

```bash
sudo mkdir -p /srv/live-transcribe/models /srv/live-transcribe/cache/huggingface /srv/live-transcribe/cache/modelscope
sudo chown -R "$USER":"$USER" /srv/live-transcribe
```

### 方式 1：从 Windows 本机直接传到服务器（免重复下载）

在 Windows PowerShell 中用 `scp` 上传到服务器 `/srv/live-transcribe/models/`：

```powershell
# 1. 翻译模型（必选）：Index-Translate-2B GGUF
scp "D:\my_projects\JustSay-v2\.amp\in\mt\index-translate-2b\models\Index-Translate-2B.Q4_K_M.gguf" user@<4080服务器IP>:/srv/live-transcribe/models/

# 2. SenseVoice Small（若跑 SenseVoice）
scp -r "C:\Users\Jason\.cache\modelscope\hub\models\iic\SenseVoiceSmall" user@<4080服务器IP>:/srv/live-transcribe/models/SenseVoiceSmall

# 3. Qwen3-ASR-1.7B（若跑 Qwen3-ASR）
scp -r "C:\Users\Jason\.cache\huggingface\hub\models--Qwen--Qwen3-ASR-1.7B\snapshots\7278e1e70fe206f11671096ffdd38061171dd6e5" user@<4080服务器IP>:/srv/live-transcribe/models/Qwen3-ASR-1.7B
```

上传后如需直接走本地目录加载（完全离线启动），修改对应配置中的模型路径：
- SenseVoice 模型改写为容器内 `/models/SenseVoiceSmall`（Docker `.env`）或 `/srv/live-transcribe/models/SenseVoiceSmall`（systemd `/etc/live-transcribe.env`）
- Qwen3-ASR 模型改写为容器内 `/models/Qwen3-ASR-1.7B`（Docker `.env`）或 `/srv/live-transcribe/models/Qwen3-ASR-1.7B`（systemd `/etc/live-transcribe.env`）

### 方式 2：服务器在线自动拉取

- 如果保持默认模型名 `iic/SenseVoiceSmall` 或 `Qwen/Qwen3-ASR-1.7B`，容器或 systemd 首次启动会自动下载并持久化缓存在 `/srv/live-transcribe/cache/`。
- **翻译模型 GGUF（默认 `Index-Translate-2B Q4_K_M`，可选 `Q8_0` / `Hy-MT3-1.8B Q8_0`）** 放入 `/srv/live-transcribe/models/`：
  ```bash
  # 默认推荐：Index-Translate-2B (Q4_K_M, ~1.25 GiB；也可直接从 Windows 本机 scp 复用)
  curl -L -o /srv/live-transcribe/models/Index-Translate-2B.Q4_K_M.gguf \
    https://huggingface.co/IndexTeam/Index-Translate-2B-GGUF/resolve/main/Index-Translate-2B.Q4_K_M.gguf

  # 可选：Index-Translate-2B (Q8_0, ~2.08 GB；国内可加 HF_ENDPOINT=https://hf-mirror.com)
  curl -L -o /srv/live-transcribe/models/Index-Translate-2B.Q8_0.gguf \
    https://huggingface.co/IndexTeam/Index-Translate-2B-GGUF/resolve/main/Index-Translate-2B.Q8_0.gguf

  # 可选：Hy-MT3-1.8B (Q8_0, ~1.91 GB，102 语种)
  curl -L -o /srv/live-transcribe/models/Hy-MT3-1.8B-Q8_0.gguf \
    https://huggingface.co/tencent/Hy-MT3-1.8B-GGUF/resolve/main/Hy-MT3-1.8B-Q8_0.gguf
  ```
  如果更换了文件名、切换为 `Hy-MT3-1.8B-Q8_0.gguf` 或升级到 `9B`，记得同步改 `.env` 的 `TRANSLATE_MODEL_FILE` / `TRANSLATE_MODEL_ALIAS`（或 `/etc/live-transcribe.env` 中的 `TRANSLATE_MODEL_PATH` / `TRANSLATE_MODEL_ALIAS`）。

---

## 三、方案 A：Docker Compose 部署（最省心，推荐）

### 1. 前置检查（NVIDIA 驱动 + Docker + NVIDIA Container Toolkit）

确认服务器已装好 NVIDIA 驱动，并安装 `docker.io` / `docker-compose-plugin` 与 `nvidia-container-toolkit`，再验证 GPU 穿透：

```bash
nvidia-smi
docker run --rm --gpus all nvidia/cuda:12.4.1-base-ubuntu22.04 nvidia-smi
```

若未装 `nvidia-container-toolkit`，在 Debian 12 按 NVIDIA 官方 APT 源安装后执行：

```bash
sudo nvidia-ctk runtime configure --runtime=docker
sudo systemctl restart docker
```

### 2. 初始化并启动服务

将仓库（或 `deploy/` 目录）拷贝到服务器，进入 `deploy/linux/docker/`：

```bash
cd deploy/linux/docker
chmod +x manage.sh

# 1) 生成 .env（首次运行会从 .env.example 复制）与数据目录
./manage.sh init

# 按需编辑 .env（例如改本地模型路径、国内镜像 PIP_INDEX_URL / HF_ENDPOINT、并发槽位等）
nano .env
```

启动其中一套组合：

```bash
# 选项 1：启动 SenseVoice Small (:50000) + Index-Translate-2B (:8080)
./manage.sh up sensevoice

# 选项 2：切换为 Qwen3-ASR-1.7B vLLM (:8000) + Index-Translate-2B (:8080)
# （会自动先停掉其他 ASR 服务，避免抢显存）
./manage.sh up qwen3

# 选项 3：切换为 Cohere Transcribe 2 (:8001) + Index-Translate-2B (:8080)
./manage.sh up cohere
```

### 3. 日常运维命令

```bash
./manage.sh status            # 查看容器状态与 GPU 显存占用
./manage.sh health            # 探活 :8080 / :50000 / :8000 / :8001 的 /health 接口
./manage.sh logs              # 实时查看全部容器日志
./manage.sh logs cohere-asr   # 仅查看 Cohere Transcribe 2 日志
./manage.sh down              # 停止并移除全部容器
```

---

## 四、方案 B：宿主机 `uv` + `systemd` 部署

适合不希望安装 Docker、由系统 `systemd` 直接托管开机自启的服务器。

### 1. 确保宿主机已有 NVIDIA CUDA Toolkit（`nvcc`）

Debian 12 下编译 CUDA 版 `llama-server` 需要 `nvcc`（`sudo apt install -y nvidia-cuda-toolkit` 或 NVIDIA 官方 Debian 12 CUDA Toolkit 仓库）：

```bash
nvidia-smi
nvcc --version
```

### 2. 编译 CUDA 版 `llama-server`（解决 Debian 12 GLIBC 2.36 问题）

进入 `deploy/linux/systemd/`：

```bash
cd deploy/linux/systemd
chmod +x *.sh

# 仅编译 llama-server（默认 CUDA_ARCH=89 匹配 RTX 4080，约 1~2 分钟）
sudo ./install_llama_cpp.sh --install-deps
```

编译产物会连同所需 `.so` 动态库安装到 `/opt/live-transcribe/llama-cpp/bin/`。

### 3. 安装 ASR 运行时（`uv` 独立 Python 3.12 + 虚拟环境）

```bash
# 仅装 SenseVoice：          sudo ./install_asr.sh sensevoice
# 仅装 Qwen3-ASR(vLLM)：     sudo ./install_asr.sh qwen3
# 仅装 Cohere Transcribe 2： sudo ./install_asr.sh cohere
# 全部安装：
sudo ./install_asr.sh all
```

> 如服务器在国内网络，可在安装前传入 PyPI 镜像环境变量，例如：
> `sudo UV_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple ./install_asr.sh both`

### 4. 安装 `systemd` 服务并启动

```bash
# 安装服务并同时启用 + 启动「SenseVoice + 翻译」
sudo ./install_services.sh --enable sensevoice --start

# 或启用并启动「Qwen3-ASR vLLM + 翻译」
sudo ./install_services.sh --enable qwen3 --start

# 或启用并启动「Cohere Transcribe 2 + 翻译」
sudo ./install_services.sh --enable cohere --start
```

配置文件位于 **`/etc/live-transcribe.env`**，改完端口、模型路径、并发数后重启对应服务生效：

```bash
sudo nano /etc/live-transcribe.env

# 切换 ASR 模型（示例：从 SenseVoice 切到 Qwen3-ASR）
sudo systemctl disable --now live-transcribe-sensevoice
sudo systemctl enable --now live-transcribe-qwen3-asr

# 检查状态、显存与接口探活
./healthcheck.sh

# 查看服务日志
journalctl -u live-transcribe-translate -u live-transcribe-qwen3-asr -f
```

---

## 五、防火墙放行与 拾声 (Sheng Live) / 落字 (Sheng Key) 客户端连接

1. **Debian 12 防火墙放行**（如开启了 `ufw`，建议仅对内网网段放行）：
   ```bash
   sudo ufw allow from 192.168.0.0/16 to any port 8080 proto tcp   # Index-Translate-2B
   sudo ufw allow from 192.168.0.0/16 to any port 50000 proto tcp  # SenseVoice Small
   sudo ufw allow from 192.168.0.0/16 to any port 8000 proto tcp   # Qwen3-ASR-1.7B
   sudo ufw allow from 192.168.0.0/16 to any port 8001 proto tcp   # Cohere Transcribe 2
   ```
   （如用原生 `nftables`，在入站规则中放行 TCP `8080` 与 `50000` / `8000` / `8001` 即可。）

2. **客户端「设置 (`Ctrl+,`)」填写方式**：
   - **SenseVoice Small**：`http://<4080服务器IP>:50000/api/v1/asr`
   - **Qwen3-ASR (`v1/audio/transcriptions`)**：`http://<4080服务器IP>:8000/v1/audio/transcriptions`
   - **Cohere Transcribe 2**：`http://<4080服务器IP>:8001/v1/audio/transcriptions`（模型填 `CohereLabs/cohere-transcribe-2.0`）
   - **FireRedVAD**：在「音频与桌面」中切换为 `FireRedVAD 神经人声检测`，服务地址留空即可自动走当前 ASR 的 `ws://<4080服务器IP>:<ASR端口>/ws/vad`
   - **Hy-MT3 混元本地翻译**：`http://<4080服务器IP>:8080/v1/chat/completions`，模型填 `Hy-MT3-1.8B`（`Hy-MT3-1.8B-Q8_0.gguf`）
   - **Index-Translate 本地专职翻译**：`http://<4080服务器IP>:8080/v1/chat/completions`，模型填 `Index-Translate-2B`（`Index-Translate-2B.Q8_0.gguf` / `Q4_K_M`）
   - **多人局域网共享**：建议客户端保持关闭「实时流式防抖预览翻译」，仅开启分句异步翻译。

---

## 六、常见问题排查

- **Docker 里启动 `translate` 提示 `failed to load model`**：检查宿主机 `/srv/live-transcribe/models/` 下是否有 `.gguf` 文件，文件名是否与 `.env` 的 `TRANSLATE_MODEL_FILE` 完全一致。
- **多人并发时 `Qwen3-ASR` + `Index-Translate` 报 CUDA Out of Memory**：
  - 在 `.env` / `/etc/live-transcribe.env` 中将 `QWEN3_GPU_MEM_UTIL` 从 `0.55` 微调为 `0.50`（或将 `QWEN3_MAX_MODEL_LEN` 从 `8192` 调为 `4096`），`TRANSLATE_CTX_TOTAL` 保持 `16384`（`-np 8` 每槽位 `2048` token 足够单句字幕翻译）。
- **国内拉取 HuggingFace / Docker 镜像慢**：
  - Docker `.env` 可设置 `PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple` 与 `HF_ENDPOINT=https://hf-mirror.com`；
  - 若使用已从 Windows 拷贝过来的本地目录权重（`/models/SenseVoiceSmall`、`/models/Qwen3-ASR-1.7B`），启动阶段**完全不需要联网**。
- **`systemd` 报 `Permission denied` 无法启动服务**：
  - 确认已用 `install_services.sh` 自动为 `live-transcribe` 系统用户设置 `/srv/live-transcribe` 读写权限与 `/opt/live-transcribe` 读取/执行权限，并确保 `/etc/live-transcribe.env` 权限为 `640` 且属组为 `live-transcribe`。
