param(
    [string]$ListenHost = "127.0.0.1",
    [int]$Port = 50000,
    [string]$Device = "auto",
    [ValidateSet("ms", "hf")]
    [string]$Hub = "ms",
    [string]$Model = "iic/SenseVoiceSmall",
    [ValidateSet("auto", "firered", "fsmn", "none")]
    [string]$VAD = "auto",
    [string]$VADModel = "",
    [string]$PythonExe = ""
)

$ErrorActionPreference = "Stop"
$DeployDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ServerScript = Join-Path $DeployDir "sensevoice_server.py"

if ([string]::IsNullOrWhiteSpace($PythonExe)) {
    $pythonCandidates = @(
        (Join-Path $DeployDir ".venv-asr\Scripts\python.exe"),
        "D:\my_projects\JustSay-v2\resources\local-service\.venv\Scripts\python.exe",
        "D:\my_projects\JustSay\python\.venv\Scripts\python.exe"
    )
    foreach ($cand in $pythonCandidates) {
        if (Test-Path $cand) {
            $PythonExe = $cand
            break
        }
    }
    if ([string]::IsNullOrWhiteSpace($PythonExe)) {
        Write-Host ""
        Write-Host "[Live Transcribe ASR] 未找到可用的 PyTorch+FunASR Python 环境。" -ForegroundColor Yellow
        Write-Host "请先在 PowerShell 中执行以下一次性初始化命令：" -ForegroundColor Cyan
        Write-Host "  py -3.12 -m venv `"$DeployDir\.venv-asr`""
        Write-Host "  `"$DeployDir\.venv-asr\Scripts\pip.exe`" install torch --index-url https://download.pytorch.org/whl/cu124"
        Write-Host "  `"$DeployDir\.venv-asr\Scripts\pip.exe`" install -r `"$DeployDir\requirements-asr.txt`""
        Write-Host ""
        exit 1
    }
}

if ($Model -eq "iic/SenseVoiceSmall") {
    $cachedModelDir = Join-Path $env:USERPROFILE ".cache\modelscope\hub\models\iic\SenseVoiceSmall"
    if (Test-Path (Join-Path $cachedModelDir "model.pt")) {
        $Model = $cachedModelDir
    }
}

if ([string]::IsNullOrWhiteSpace($VADModel)) {
    $localVAD = Join-Path $DeployDir "models\FireRedVAD"
    if (Test-Path $localVAD) {
        $VADModel = $localVAD
    }
}

Write-Host "[Live Transcribe ASR] 启动 SenseVoice Small 服务..." -ForegroundColor Green
Write-Host "  Python: $PythonExe"
Write-Host "  地址:   http://${ListenHost}:${Port}/api/v1/asr"
Write-Host "  VAD WS: ws://${ListenHost}:${Port}/ws/vad (mode=$VAD)"
Write-Host "  模型:   $Model (hub=$Hub, device=$Device)"
Write-Host ""

$pyArgs = @(
    $ServerScript,
    "--host", $ListenHost,
    "--port", "$Port",
    "--model", $Model,
    "--device", $Device,
    "--hub", $Hub,
    "--vad", $VAD
)
if (-not [string]::IsNullOrWhiteSpace($VADModel)) {
    $pyArgs += @("--vad-model", $VADModel)
}

& $PythonExe @pyArgs
