# build-installer.ps1 — 一键出 Windows 安装包: wails build → 提取版本号 → ISCC 编译
# 用法: powershell -NoProfile -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
# 产物: build\installer\output\AFD-Client-Setup-v<版本>.exe
# 依赖: wails CLI (go\bin\wails.exe) + Inno Setup 6 (ISCC.exe)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
Set-Location $repoRoot

# 1) 编译客户端
$wails = Join-Path $env:USERPROFILE 'go\bin\wails.exe'
if (-not (Test-Path $wails)) { $wails = 'wails' }
& $wails build
if ($LASTEXITCODE -ne 0) { throw 'wails build failed' }

# 2) 版本号取自 app.go (单一事实来源)
$verLine = Select-String -Path (Join-Path $repoRoot 'app.go') -Pattern 'appVersion\s*=\s*"v([^"]+)"'
if (-not $verLine) { throw 'app.go 里找不到 appVersion' }
$ver = $verLine.Matches[0].Groups[1].Value
"version: $ver"

# 3) 定位 ISCC 并编译安装包
$iscc = Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe'
if (-not (Test-Path $iscc)) { $iscc = "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe" }
if (-not (Test-Path $iscc)) { throw 'ISCC.exe not found (winget install JRSoftware.InnoSetup)' }
& $iscc "/DAppVersion=$ver" (Join-Path $PSScriptRoot 'afd-client.iss')
if ($LASTEXITCODE -ne 0) { throw 'ISCC compile failed' }

$out = Join-Path $PSScriptRoot "output\AFD-Client-Setup-v$ver.exe"
"OK $out ($([Math]::Round((Get-Item $out).Length/1MB, 2)) MB)"

# 4) 便携 zip (免安装: 单 exe, 解压即用)
$portable = Join-Path $PSScriptRoot "output\AFD-Client-Portable-v$ver.zip"
Compress-Archive -Force -Path (Join-Path $repoRoot 'build\bin\afd-client.exe') -DestinationPath $portable
"OK $portable ($([Math]::Round((Get-Item $portable).Length/1MB, 2)) MB)"
