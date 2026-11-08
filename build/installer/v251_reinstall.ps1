# v251_reinstall.ps1 - 退出旧实例 → 静默重装 v0.25.1 → 启动 → 校验版本
$ErrorActionPreference = 'Continue'
Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1
Start-Process "$PSScriptRoot\output\AFD-Client-Setup-v0.25.1.exe" -ArgumentList '/VERYSILENT','/NORESTART' -Wait
Start-Sleep -Seconds 1
$exe = "$env:LOCALAPPDATA\Programs\afd-client\afd-client.exe"
Write-Host "installed version: $((Get-Item $exe).VersionInfo.ProductVersion)"
Start-Process $exe
Start-Sleep -Seconds 5
$p = Get-Process afd-client -ErrorAction SilentlyContinue
Write-Host "running: $([bool]$p)"
