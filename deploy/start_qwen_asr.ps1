param(
    [string]$ListenHost = "127.0.0.1",
    [int]$Port = 8000,
    [string]$Device = "auto",
    [ValidateSet("bfloat16", "float16", "float32")]
    [string]$Dtype = "bfloat16",
    [string]$Model = "Qwen/Qwen3-ASR-1.7B",
    [ValidateSet("auto", "firered", "none")]
    [string]$VAD = "auto",
    [string]$VADModel = "",
    [string]$PythonExe = ""
)

$ErrorActionPreference = "Stop"
$DeployDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ServerScript = Join-Path $DeployDir "qwen3_asr_server.py"

if ([string]::IsNullOrWhiteSpace($PythonExe)) {
    $pythonCandidates = @(
        (Join-Path $DeployDir ".venv-qwen\Scripts\python.exe"),
        "D:\my_projects\JustSay-v2\resources\local-service-qwen\.venv\Scripts\python.exe"
    )
    foreach ($cand in $pythonCandidates) {
        if (Test-Path $cand) {
            $PythonExe = $cand
            break
        }
    }
    if ([string]::IsNullOrWhiteSpace($PythonExe)) {
        Write-Host ""
        Write-Host "[Live Transcribe Qwen3-ASR] 未找到可用的 PyTorch+qwen-asr Python 环境。" -ForegroundColor Yellow
        Write-Host "请先安装 torch 与 qwen-asr 后重试，或通过 -PythonExe 指定 Python 路径。" -ForegroundColor Cyan
        Write-Host ""
        exit 1
    }
}

if ($Model -eq "Qwen/Qwen3-ASR-1.7B") {
    $hfSnapshots = Join-Path $env:USERPROFILE ".cache\huggingface\hub\models--Qwen--Qwen3-ASR-1.7B\snapshots"
    if (Test-Path $hfSnapshots) {
        $snap = Get-ChildItem $hfSnapshots -Directory -ErrorAction SilentlyContinue | Where-Object {
            Test-Path (Join-Path $_.FullName "config.json")
        } | Select-Object -First 1
        if ($snap) {
            $Model = $snap.FullName
        }
    }
}

if ([string]::IsNullOrWhiteSpace($VADModel)) {
    $localVAD = Join-Path $DeployDir "models\FireRedVAD"
    if (Test-Path $localVAD) {
        $VADModel = $localVAD
    }
}

Write-Host "[Live Transcribe Qwen3-ASR] 启动 Qwen3-ASR-1.7B 服务..." -ForegroundColor Green
Write-Host "  Python: $PythonExe"
Write-Host "  地址:   http://${ListenHost}:${Port}/v1/audio/transcriptions"
Write-Host "  VAD WS: ws://${ListenHost}:${Port}/ws/vad (mode=$VAD)"
Write-Host "  模型:   $Model (device=$Device, dtype=$Dtype)"
Write-Host ""

$pyArgs = @(
    $ServerScript,
    "--host", $ListenHost,
    "--port", "$Port",
    "--model", $Model,
    "--device", $Device,
    "--dtype", $Dtype,
    "--vad", $VAD
)
if (-not [string]::IsNullOrWhiteSpace($VADModel)) {
    $pyArgs += @("--vad-model", $VADModel)
}

& $PythonExe @pyArgs
