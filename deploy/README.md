# 本机与服务器 GPU 部署指南

> **Debian 12 + RTX 4080 16GB 内网服务器部署**（Docker Compose 与 宿主机 `uv + systemd` 两套开箱即用套件）：请直接查看 [**`deploy/linux/README.md`**](linux/README.md)。

本目录默认提供与 **拾声 (Sheng Live) / 落字 (Sheng Key)** 客户端开箱即用的 Windows 本机服务端脚本（RTX 4060 Ti 16GB）：

- **语音识别 (ASR)**：
  - `CohereLabs/cohere-transcribe-2.0`（2B 参数 / `-Nano` 为 450M，`clean` 去口癖 / `verbatim` 逐字双模式，中/日/英/韩 14 语种，约 `4~6 GB` 显存，推荐）
  - `iic/SenseVoiceSmall`（FunASR CUDA，约占 `1.0~1.5 GB` 显存，单句毫秒级响应）
  - `Qwen/Qwen3-ASR-1.7B`（中英日及粤语/22 方言，支持 OpenAI `/v1/audio/transcriptions`）
- **神经人声检测 (FireRedVAD)**：
  - 仅 `0.6M` 参数 CPU ONNX 模型（约 `2.3 MB` 权重），内嵌于上述 ASR 服务并暴露 `/ws/vad` 流式接口，也可通过 `start_vad.ps1` 独立部署（端口 `50001`）
- **实时字幕翻译**（端口 `8080`）：
  - **`Index-Translate-2B` (`Q4_K_M` 默认，约 `1.54 GiB` 显存；可选 `Q8_0` 约 `2.08 GB`)**：中/英/日/韩专职实时字幕翻译（自动禁用思考模式，默认 `-Preset index-translate -Quant Q4_K_M`）
  - **`Hy-MT3-1.8B` (`Q8_0` 可选，约 `1.91 GB`)**：腾讯混元第三代多语种翻译（102 语种，无默认 system 提示词，`-Preset hy-mt3 -Quant Q8_0`）

两个服务同卡运行总显存仅占 **`~3~4 GB / 16 GB`**，单机体验流畅，也足以支持局域网内多人同时接入。

> [!TIP]
> `start_asr.ps1` 与 `start_translate.ps1` 会自动检测并直接复用本机已有权重（如 ModelScope 缓存中的 `SenseVoiceSmall`、`JustSay-v2` 中的 `Index-Translate-2B.Q4_K_M.gguf`、CUDA `llama-server.exe` 与 `funasr` 环境），**无需重复下载**。

---

## 一、部署语音识别服务（SenseVoice / Cohere Transcribe 2）

### 方式 A：SenseVoice Small（端口 `50000`）

1. 若本机已有 `funasr + torch(CUDA)` 虚拟环境（如 `JustSay-v2\resources\local-service\.venv`），**可直接跳过安装**，`start_asr.ps1` 会自动复用；否则新建环境仅需安装以下精简依赖：

```powershell
py -3.12 -m venv deploy\.venv-asr
deploy\.venv-asr\Scripts\pip.exe install torch --index-url https://download.pytorch.org/whl/cu124
deploy\.venv-asr\Scripts\pip.exe install -r deploy\requirements-asr.txt
```

2. 启动 ASR 服务（默认同时启用内嵌 FireRedVAD 与 `/ws/vad`）：

```powershell
powershell -ExecutionPolicy Bypass -File deploy\start_asr.ps1
```

### 方式 B：Cohere Transcribe 2（端口 `8001`，推荐）

1. 初始化 Cohere Transcribe 2 虚拟环境（需 `transformers >= 5.27.0`）：

```powershell
py -3.12 -m venv deploy\.venv-cohere
deploy\.venv-cohere\Scripts\pip.exe install torch --index-url https://download.pytorch.org/whl/cu128
deploy\.venv-cohere\Scripts\pip.exe install -r deploy\requirements-cohere.txt
```

2. 启动 Cohere Transcribe 2 服务（默认 2B + `clean` 去口癖模式 + 内嵌 FireRedVAD）：

```powershell
powershell -ExecutionPolicy Bypass -File deploy\start_cohere_asr.ps1
# 如需超低显存 Nano 版（450M，约 1~2 GB）：
powershell -ExecutionPolicy Bypass -File deploy\start_cohere_asr.ps1 -Nano
```

### 可选：独立启动 FireRedVAD 服务（端口 `50001`，纯 CPU）

若使用第三方远程 ASR（未内嵌 `/ws/vad`），或希望把流式 VAD 拆分为独立服务：

```powershell
py -3.12 -m venv deploy\.venv-vad
deploy\.venv-vad\Scripts\pip.exe install -r deploy\requirements-vad.txt
powershell -ExecutionPolicy Bypass -File deploy\start_vad.ps1
```

可选参数示例（如后续开放给局域网其他机器使用）：

```powershell
powershell -ExecutionPolicy Bypass -File deploy\start_asr.ps1 -ListenHost 0.0.0.0 -Port 50000
powershell -ExecutionPolicy Bypass -File deploy\start_cohere_asr.ps1 -ListenHost 0.0.0.0 -Port 8001
```

---

## 二、部署本地翻译服务（默认 `Index-Translate-2B Q4_K_M`，可选 `Q8_0` / `Hy-MT3-1.8B Q8_0`，端口 `8080`）

1. 安装带 CUDA 支持的 `llama.cpp`（确保 `llama-server` 可用）：
   - **WinGet**：`winget install ggml.llamacpp`
   - 或从 `ggml-org/llama.cpp` Releases 下载 `llama-*-bin-win-cuda-cu12.4-x64.zip` 解压并将目录加入系统 `PATH`。

2. 启动翻译服务（脚本默认 `-Preset index-translate -Quant Q4_K_M`，未找到本地精确量化文件时自动从 HuggingFace 拉取）：
   - **默认推荐：`Index-Translate-2B (Q4_K_M)`**（速度快、省显存，自动复用本机已有权重）：
     ```powershell
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1
     ```
   - **可选：`Index-Translate-2B (Q8_0)`**（`IndexTeam/Index-Translate-2B-GGUF` → `Index-Translate-2B.Q8_0.gguf`）：
     ```powershell
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1 -Preset index-translate -Quant Q8_0
     ```
   - **可选：`Hy-MT3-1.8B (Q8_0)`**（`tencent/Hy-MT3-1.8B-GGUF` → `Hy-MT3-1.8B-Q8_0.gguf`，102 语种，官方推荐 `--jinja`）：
     ```powershell
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1 -Preset hy-mt3 -Quant Q8_0
     ```
   - **国内网络预先下载到 `deploy\models\`（可选）**：
     ```powershell
     # Index-Translate-2B Q8_0 (ModelScope)
     deploy\.venv-asr\Scripts\python.exe -c "from modelscope import snapshot_download; snapshot_download('IndexTeam/Index-Translate-2B-GGUF', allow_patterns=['Index-Translate-2B.Q8_0.gguf'], local_dir='deploy/models')"
     # Hy-MT3-1.8B Q8_0 (ModelScope / HuggingFace)
     deploy\.venv-cohere\Scripts\python.exe -c "from huggingface_hub import hf_hub_download; hf_hub_download('tencent/Hy-MT3-1.8B-GGUF', 'Hy-MT3-1.8B-Q8_0.gguf', local_dir='deploy/models')"
     ```
   - 局域网多人高频共享可增加 `-ListenHost 0.0.0.0 -Parallel 8`。

> 脚本默认开启 `-ngl 99`（全层加载进 GPU）、`-fa on`（Flash Attention）、`-np 4`（4 路并发批处理）；`hy-mt3` 预设开启 `--jinja`，`index-translate` 预设开启 `--reasoning off`。

---

## 三、在 拾声 (Sheng Live) / 落字 (Sheng Key) 客户端连接

打开应用的 **「设置 (Ctrl+,)」**：

1. **「语音识别」选项卡**：
   - 若跑 SenseVoice：识别引擎选 **`SenseVoice Small`**，地址 **`http://127.0.0.1:50000/api/v1/asr`**
   - 若跑 Cohere：识别引擎选 **`Cohere Transcribe 2`**，地址 **`http://127.0.0.1:8001/v1/audio/transcriptions`**，模型填 **`CohereLabs/cohere-transcribe-2.0`**（或 `-nano`），按需切换 **`顺滑模式 (clean)` / `逐字模式 (verbatim)`**
   - API Key 留空，点击 **`测试连接`** 显示 `✓ 连接成功` 即可
2. **「音频与桌面」选项卡（可选开启 FireRedVAD）**：
   - `VAD 语音活动检测模式` 切换为 **`FireRedVAD 神经人声检测`**
   - `FireRedVAD 服务地址` 留空即可自动复用上方 ASR 服务的 **`/ws/vad`**（若使用独立 `start_vad.ps1` 则填 `ws://127.0.0.1:50001/ws/vad`）
   - 点击 **`测试 VAD 连接`** 显示 `✓ 连接成功 (firered-onnx)` 即可
3. **「翻译」选项卡**：
   - 若跑混元翻译：选择 **`Hy-MT3 混元本地翻译 (Q8_0 · 102 语种 · 推荐)`**（模型自动填 **`Hy-MT3-1.8B`**，无 system 提示词 + 官方采样参数）
   - 若跑 Index-Translate：选择 **`Index-Translate 本地专职翻译 (Q8_0/Q4 · 中/英/日)`**（模型自动填 **`Index-Translate-2B`**，自动禁思考）
   - 接口地址自动填充为 **`http://127.0.0.1:8080/v1/chat/completions`**
   - 按需要选择目标语言（如 `简体中文`、`English`、`日本語`、`한국어`），API Key 留空，点击 **`测试翻译连接`** 验证后点 **`保存`**

---

## 四、局域网共享 & 后续迁移到 RTX 4080 内网服务器

- **局域网多人共享**：
  1. 启动两个脚本时都传入 `-ListenHost 0.0.0.0`（翻译建议 `-Parallel 8`）。
  2. 在 Windows 防火墙放行 TCP `50000` 与 `8080` 入站规则。
  3. 客户端把 `127.0.0.1` 改成主机局域网 IP；多人共享时建议客户端保持关闭「实时流式防抖预览翻译」，仅保留分句异步翻译即可。
- **后续迁移至 Debian 12 + RTX 4080 16GB 内网服务器**：
  1. 请直接按照 [**`deploy/linux/README.md`**](linux/README.md) 使用 `deploy/linux/docker/`（Docker Compose）或 `deploy/linux/systemd/`（`uv` + `systemd`）一键部署（含迁移复用本机权重的 `scp` 命令）。
  2. 在客户端只需把两处 URL 中的 IP 改成 4080 服务器 IP，无须改动程序本身；4080 带宽下也可把翻译切换成 `Index-Translate-9B-GGUF`（`Q4_K_M`）。
