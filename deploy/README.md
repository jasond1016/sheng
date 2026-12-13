# 本机与服务器 GPU 部署指南

> **Debian 12 + RTX 4080 16GB 内网服务器部署**（Docker Compose 与 宿主机 `uv + systemd` 两套开箱即用套件）：请直接查看 [**`deploy/linux/README.md`**](linux/README.md)。

本目录默认提供与 **拾声 (Sheng Live) / 落字 (Sheng Key)** 客户端开箱即用的 Windows 本机服务端脚本（RTX 4060 Ti 16GB）：

- **语音识别 (ASR)**：`iic/SenseVoiceSmall`（Python 内置线程 HTTP + FunASR CUDA，约占 `1.0~1.5 GB` 显存，单句毫秒级响应）
- **实时字幕翻译**：`Index-Translate-2B`（`llama-server` GGUF + 多槽位并发批处理 + 禁用思考模式，约占 `1.5~2.3 GB` 显存，中/日/英三语极低延迟）

两个服务同卡运行总显存仅占 **`~3~4 GB / 16 GB`**，单机体验流畅，也足以支持局域网内多人同时接入。

> [!TIP]
> `start_asr.ps1` 与 `start_translate.ps1` 会自动检测并直接复用本机已有权重（如 ModelScope 缓存中的 `SenseVoiceSmall`、`JustSay-v2` 中的 `Index-Translate-2B.Q4_K_M.gguf`、CUDA `llama-server.exe` 与 `funasr` 环境），**无需重复下载**。

---

## 一、部署 SenseVoice Small（端口 `50000`）

1. 若本机已有 `funasr + torch(CUDA)` 虚拟环境（如 `JustSay-v2\resources\local-service\.venv`），**可直接跳过安装**，`start_asr.ps1` 会自动复用；否则新建环境仅需安装以下精简依赖：

```powershell
py -3.12 -m venv deploy\.venv-asr
deploy\.venv-asr\Scripts\pip.exe install torch --index-url https://download.pytorch.org/whl/cu124
deploy\.venv-asr\Scripts\pip.exe install -r deploy\requirements-asr.txt
```

2. 启动 ASR 服务（首次启动会自动从 ModelScope 拉取模型，约几百 MB）：

```powershell
powershell -ExecutionPolicy Bypass -File deploy\start_asr.ps1
```

可选参数示例（如后续开放给局域网其他机器使用）：

```powershell
powershell -ExecutionPolicy Bypass -File deploy\start_asr.ps1 -ListenHost 0.0.0.0 -Port 50000
```

---

## 二、部署 Index-Translate-2B（端口 `8080`）

1. 安装带 CUDA 支持的 `llama.cpp`（确保 `llama-server` 可用）：
   - **WinGet**：`winget install ggml.llamacpp`
   - 或从 `ggml-org/llama.cpp` Releases 下载 `llama-*-bin-win-cuda-cu12.4-x64.zip` 解压并将目录加入系统 `PATH`。

2. 启动翻译服务：
   - **方式 A（自动从 HuggingFace 下载并缓存 `Q8_0`）**：
     ```powershell
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1
     ```
   - **方式 B（国内网络通过 ModelScope 预先下载到 `deploy\models\`）**：
     ```powershell
     deploy\.venv-asr\Scripts\python.exe -c "from modelscope import snapshot_download; snapshot_download('IndexTeam/Index-Translate-2B-GGUF', allow_patterns=['*Q8_0.gguf'], local_dir='deploy/models')"
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1
     ```
   - 默认参数会优先复用本机已有的 `Index-Translate-2B.Q4_K_M.gguf`；如需升级为 `Q8_0` 或局域网多人高频共享并提高并发槽位 `-Parallel 8`：
     ```powershell
     powershell -ExecutionPolicy Bypass -File deploy\start_translate.ps1 -Quant Q4_K_M -ListenHost 0.0.0.0 -Parallel 8
     ```

> 脚本已默认开启 `-ngl 99`（全层加载进 GPU）、`-fa on`（Flash Attention）、`-np 4`（4 路并发批处理）和 `--reasoning off`（关闭思考过程，大幅降低实时字幕延迟）。

---

## 三、在 拾声 (Sheng Live) / 落字 (Sheng Key) 客户端连接

打开应用的 **「设置 (Ctrl+,)」**：

1. **「语音识别」选项卡**：
   - 识别引擎选择 **`SenseVoice Small`**
   - 服务地址保持默认 **`http://127.0.0.1:50000/api/v1/asr`**
   - API Key 留空，点击 **`测试连接`** 显示 `✓ 连接成功` 即可
2. **「翻译」选项卡**：
   - 翻译服务选择 **`Index-Translate 本地专职翻译 (推荐 · 英/日/中)`**
   - 接口地址自动填充为 **`http://127.0.0.1:8080/v1/chat/completions`**
   - 模型名称自动填充为 **`Index-Translate-2B`**
   - 按需要选择目标语言（如 `简体中文`、`English`、`日本語`），API Key 留空，点击 **`测试翻译连接`** 验证后点 **`保存`**

---

## 四、局域网共享 & 后续迁移到 RTX 4080 内网服务器

- **局域网多人共享**：
  1. 启动两个脚本时都传入 `-ListenHost 0.0.0.0`（翻译建议 `-Parallel 8`）。
  2. 在 Windows 防火墙放行 TCP `50000` 与 `8080` 入站规则。
  3. 客户端把 `127.0.0.1` 改成主机局域网 IP；多人共享时建议客户端保持关闭「实时流式防抖预览翻译」，仅保留分句异步翻译即可。
- **后续迁移至 Debian 12 + RTX 4080 16GB 内网服务器**：
  1. 请直接按照 [**`deploy/linux/README.md`**](linux/README.md) 使用 `deploy/linux/docker/`（Docker Compose）或 `deploy/linux/systemd/`（`uv` + `systemd`）一键部署（含迁移复用本机权重的 `scp` 命令）。
  2. 在客户端只需把两处 URL 中的 IP 改成 4080 服务器 IP，无须改动程序本身；4080 带宽下也可把翻译切换成 `Index-Translate-9B-GGUF`（`Q4_K_M`）。
