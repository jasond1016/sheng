param(
    [ValidateSet("index-translate", "hy-mt3")]
    [string]$Preset = "index-translate",
    [ValidateSet("Q8_0", "Q4_K_M")]
    [string]$Quant = "Q4_K_M",
    [string]$ModelPath = "",
    [string]$ListenHost = "127.0.0.1",
    [int]$Port = 8080,
    [int]$Parallel = 4,
    [int]$CtxPerSlot = 2048,
    [string]$LlamaServer = "",
    [string]$ModelAlias = ""
)

$ErrorActionPreference = "Stop"
$DeployDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ModelsDir = Join-Path $DeployDir "models"

$resolvedServer = $null
if (-not [string]::IsNullOrWhiteSpace($LlamaServer)) {
    if (Test-Path $LlamaServer) {
        $resolvedServer = (Resolve-Path $LlamaServer).Path
    } else {
        $cmd = Get-Command $LlamaServer -ErrorAction SilentlyContinue
        if ($cmd) { $resolvedServer = $cmd.Source }
    }
} else {
    $serverCandidates = @(
        "D:\my_projects\JustSay-v2\.amp\in\mt\index-translate-2b\bin\llama\llama-server.exe",
        "D:\AI\llama\llama-server.exe"
    )
    foreach ($cand in $serverCandidates) {
        if (Test-Path $cand) {
            $resolvedServer = $cand
            break
        }
    }
    if (-not $resolvedServer) {
        $cmd = Get-Command "llama-server" -ErrorAction SilentlyContinue
        if ($cmd) { $resolvedServer = $cmd.Source }
    }
}

if (-not $resolvedServer) {
    Write-Host ""
    Write-Host "[Live Transcribe Translate] 未检测到 llama-server 可执行文件。" -ForegroundColor Yellow
    Write-Host "请先安装 CUDA 版 llama.cpp（或将其所在目录加入 PATH）：" -ForegroundColor Cyan
    Write-Host "  方式 1 (WinGet): winget install ggml.llamacpp"
    Write-Host "  方式 2 (预编译包): 从 https://github.com/ggml-org/llama.cpp/releases 下载 CUDA 版并解压"
    Write-Host ""
    exit 1
}

$serverDir = Split-Path -Parent $resolvedServer
if ($env:PATH -notlike "*$serverDir*") {
    $env:PATH = "$serverDir;$env:PATH"
}

$ctxTotal = [Math]::Max(2048, $Parallel * $CtxPerSlot)
$sharedModelsDir = "D:\my_projects\JustSay-v2\.amp\in\mt\index-translate-2b\models"

if ($Preset -eq "hy-mt3") {
    if ([string]::IsNullOrWhiteSpace($ModelAlias)) {
        $ModelAlias = "Hy-MT3-1.8B"
    }
    $localCandidates = @(
        (Join-Path $ModelsDir "Hy-MT3-1.8B-$Quant.gguf"),
        (Join-Path $ModelsDir "Hy-MT3-1.8B.$Quant.gguf")
    )
    $hfSpec = "tencent/Hy-MT3-1.8B-GGUF:$Quant"
    $argsList = @(
        "-ngl", "99",
        "-fa", "on",
        "-np", "$Parallel",
        "-c", "$ctxTotal",
        "--jinja",
        "--alias", $ModelAlias,
        "--host", $ListenHost,
        "--port", "$Port"
    )
} else {
    if ([string]::IsNullOrWhiteSpace($ModelAlias)) {
        $ModelAlias = "Index-Translate-2B"
    }
    $localCandidates = @(
        (Join-Path $ModelsDir "Index-Translate-2B.$Quant.gguf"),
        (Join-Path $sharedModelsDir "Index-Translate-2B.$Quant.gguf")
    )
    $hfSpec = "IndexTeam/Index-Translate-2B-GGUF:$Quant"
    $argsList = @(
        "-ngl", "99",
        "-fa", "on",
        "-np", "$Parallel",
        "-c", "$ctxTotal",
        "--reasoning", "off",
        "--alias", $ModelAlias,
        "--host", $ListenHost,
        "--port", "$Port"
    )
}

$resolvedModel = $null
if (-not [string]::IsNullOrWhiteSpace($ModelPath)) {
    if (-not (Test-Path $ModelPath)) {
        Write-Host "[错误] 指定的模型文件不存在: $ModelPath" -ForegroundColor Red
        exit 1
    }
    $resolvedModel = (Resolve-Path $ModelPath).Path
} else {
    foreach ($cand in $localCandidates) {
        if (Test-Path $cand) {
            $resolvedModel = $cand
            break
        }
    }
}

Write-Host "[Live Transcribe Translate] 启动翻译服务 (Preset=$Preset, Quant=$Quant)..." -ForegroundColor Green
if ($resolvedModel) {
    $argsList = @("-m", $resolvedModel) + $argsList
    Write-Host "  模型来源:     本地 GGUF -> $resolvedModel"
} else {
    $argsList = @("-hf", $hfSpec) + $argsList
    Write-Host "  模型来源:     HuggingFace 自动拉取 -> $hfSpec" -ForegroundColor Cyan
}
Write-Host "  llama-server: $resolvedServer"
Write-Host "  OpenAI 接口:  http://${ListenHost}:${Port}/v1/chat/completions"
if ($Preset -eq "hy-mt3") {
    Write-Host "  模型别名:     $ModelAlias | 并发槽位: $Parallel | FlashAttn: on | Jinja: on"
} else {
    Write-Host "  模型别名:     $ModelAlias | 并发槽位: $Parallel | FlashAttn: on | Reasoning: off"
}
Write-Host ""

& $resolvedServer @argsList
