param(
    [string]$ListenHost = "127.0.0.1",
    [int]$Port = 50001,
    [string]$Model = "Mazino0/fire-red-streaming-vad-onnx",
    [ValidateSet("auto", "onnx", "torch")]
    [string]$Backend = "auto",
    [double]$Threshold = 0.40,
    [string]$PythonExe = ""
)

$ErrorActionPreference = "Stop"
$DeployDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ServerScript = Join-Path $DeployDir "firered_vad_server.py"

if ([string]::IsNullOrWhiteSpace($PythonExe)) {
    $pythonCandidates = @(
        (Join-Path $DeployDir ".venv-vad\Scripts\python.exe"),
        (Join-Path $DeployDir ".venv-cohere\Scripts\python.exe"),
        (Join-Path $DeployDir ".venv-asr\Scripts\python.exe"),
        (Join-Path $DeployDir ".venv-qwen\Scripts\python.exe"),
        "D:\my_projects\JustSay-v2\resources\local-service\.venv\Scripts\python.exe"
    )
    foreach ($cand in $pythonCandidates) {
        if (Test-Path $cand) {
            $PythonExe = $cand
            break
        }
    }
    if ([string]::IsNullOrWhiteSpace($PythonExe)) {
        Write-Host ""
        Write-Host "[Live Transcribe FireRedVAD] 未找到 Python 环境。" -ForegroundColor Yellow
        Write-Host "请先在 PowerShell 中执行以下初始化命令（仅 CPU 依赖，无需 CUDA）：" -ForegroundColor Cyan
        Write-Host "  py -3.12 -m venv `"$DeployDir\.venv-vad`""
        Write-Host "  `"$DeployDir\.venv-vad\Scripts\pip.exe`" install -r `"$DeployDir\requirements-vad.txt`""
        Write-Host ""
        exit 1
    }
}

$localVAD = Join-Path $DeployDir "models\FireRedVAD"
if ($Model -eq "Mazino0/fire-red-streaming-vad-onnx" -and (Test-Path $localVAD)) {
    $Model = $localVAD
}

Write-Host "[Live Transcribe FireRedVAD] 启动独立 FireRedVAD 服务..." -ForegroundColor Green
Write-Host "  Python:    $PythonExe"
Write-Host "  WebSocket: ws://${ListenHost}:${Port}/ws/vad"
Write-Host "  HTTP 检测: http://${ListenHost}:${Port}/v1/vad/detect"
Write-Host "  模型:      $Model (backend=$Backend, threshold=$Threshold)"
Write-Host ""

& $PythonExe $ServerScript `
    --host $ListenHost `
    --port $Port `
    --model $Model `
    --backend $Backend `
    --threshold $Threshold
