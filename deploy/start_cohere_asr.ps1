param(
    [string]$ListenHost = "127.0.0.1",
    [int]$Port = 8001,
    [string]$Device = "auto",
    [ValidateSet("bfloat16", "float16", "float32")]
    [string]$Dtype = "bfloat16",
    [string]$Model = "CohereLabs/cohere-transcribe-2.0",
    [switch]$Nano,
    [ValidateSet("clean", "verbatim")]
    [string]$TranscriptMode = "clean",
    [ValidateSet("auto", "firered", "none")]
    [string]$VAD = "auto",
    [string]$VADModel = "",
    [string]$PythonExe = ""
)

$ErrorActionPreference = "Stop"
$DeployDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ServerScript = Join-Path $DeployDir "cohere_asr_server.py"

if ($Nano -and $Model -eq "CohereLabs/cohere-transcribe-2.0") {
    $Model = "CohereLabs/cohere-transcribe-2.0-nano"
}

if ([string]::IsNullOrWhiteSpace($PythonExe)) {
    $pythonCandidates = @(
        (Join-Path $DeployDir ".venv-cohere\Scripts\python.exe"),
        (Join-Path $DeployDir ".venv-asr\Scripts\python.exe")
    )
    foreach ($cand in $pythonCandidates) {
        if (Test-Path $cand) {
            $PythonExe = $cand
            break
        }
    }
    if ([string]::IsNullOrWhiteSpace($PythonExe)) {
        Write-Host ""
        Write-Host "[Live Transcribe Cohere ASR] 未找到 Python 虚拟环境。" -ForegroundColor Yellow
        Write-Host "请先在 PowerShell 中执行以下一次性初始化命令：" -ForegroundColor Cyan
        Write-Host "  py -3.12 -m venv `"$DeployDir\.venv-cohere`""
        Write-Host "  `"$DeployDir\.venv-cohere\Scripts\pip.exe`" install torch --index-url https://download.pytorch.org/whl/cu128"
        Write-Host "  `"$DeployDir\.venv-cohere\Scripts\pip.exe`" install -r `"$DeployDir\requirements-cohere.txt`""
        Write-Host ""
        exit 1
    }
}

$hfRepoCacheMap = @{
    "CohereLabs/cohere-transcribe-2.0"      = "models--CohereLabs--cohere-transcribe-2.0"
    "CohereLabs/cohere-transcribe-2.0-nano" = "models--CohereLabs--cohere-transcribe-2.0-nano"
}
if ($hfRepoCacheMap.ContainsKey($Model)) {
    $hfSnapshots = Join-Path $env:USERPROFILE ".cache\huggingface\hub\$($hfRepoCacheMap[$Model])\snapshots"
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

Write-Host "[Live Transcribe Cohere ASR] 启动 Cohere Transcribe 2 服务..." -ForegroundColor Green
Write-Host "  Python: $PythonExe"
Write-Host "  地址:   http://${ListenHost}:${Port}/v1/audio/transcriptions"
Write-Host "  VAD WS: ws://${ListenHost}:${Port}/ws/vad (mode=$VAD)"
Write-Host "  模型:   $Model (device=$Device, dtype=$Dtype, transcript_mode=$TranscriptMode)"
Write-Host ""

$pyArgs = @(
    $ServerScript,
    "--host", $ListenHost,
    "--port", "$Port",
    "--model", $Model,
    "--device", $Device,
    "--dtype", $Dtype,
    "--transcript-mode", $TranscriptMode,
    "--vad", $VAD
)
if (-not [string]::IsNullOrWhiteSpace($VADModel)) {
    $pyArgs += @("--vad-model", $VADModel)
}

& $PythonExe @pyArgs
