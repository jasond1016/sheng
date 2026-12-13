param(
    [string]$Distro = "Ubuntu-22.04",
    [string]$ListenHost = "0.0.0.0",
    [int]$Port = 8000,
    [double]$GpuMemoryUtilization = 0.55,
    [int]$MaxModelLen = 8192,
    [string]$VenvPath = "/home/jasonw/.venvs/qwen3-asr-vllm",
    [string]$ModelPath = ""
)

$ErrorActionPreference = "Stop"

if ([string]::IsNullOrWhiteSpace($ModelPath)) {
    $hfSnapshots = Join-Path $env:USERPROFILE ".cache\huggingface\hub\models--Qwen--Qwen3-ASR-1.7B\snapshots"
    if (Test-Path $hfSnapshots) {
        $snap = Get-ChildItem $hfSnapshots -Directory -ErrorAction SilentlyContinue | Where-Object {
            Test-Path (Join-Path $_.FullName "config.json")
        } | Select-Object -First 1
        if ($snap) {
            # Convert Windows path C:\Users\... to WSL path /mnt/c/Users/...
            $winPath = $snap.FullName
            $drive = $winPath.Substring(0, 1).ToLower()
            $rest = $winPath.Substring(2).Replace("\", "/")
            $ModelPath = "/mnt/${drive}${rest}"
        }
    }
    if ([string]::IsNullOrWhiteSpace($ModelPath)) {
        $ModelPath = "Qwen/Qwen3-ASR-1.7B"
    }
}

$winScript = (Resolve-Path (Join-Path (Split-Path -Parent $MyInvocation.MyCommand.Path) "qwen3_asr_server.py")).Path
$scriptDrive = $winScript.Substring(0, 1).ToLower()
$scriptRest = $winScript.Substring(2).Replace("\", "/")
$wslScript = "/mnt/${scriptDrive}${scriptRest}"

Write-Host "[Live Transcribe WSL2 Qwen3-ASR] 启动 vLLM CUDA 服务..." -ForegroundColor Green
Write-Host "  Distro: $Distro | Venv: $VenvPath"
Write-Host "  地址:   http://127.0.0.1:${Port}/v1/audio/transcriptions (WSL bind ${ListenHost}:${Port})"
Write-Host "  模型:   $ModelPath"
Write-Host "  参数:   backend=vllm | gpu_memory_utilization=$GpuMemoryUtilization | max_model_len=$MaxModelLen"
Write-Host ""

$bashCmd = "exec '$VenvPath/bin/python' '$wslScript' --backend vllm --host '$ListenHost' --port $Port --model '$ModelPath' --gpu-memory-utilization $GpuMemoryUtilization --max-model-len $MaxModelLen"
& wsl -d $Distro -- bash -lc $bashCmd
