# build-installer.ps1 — 一键出 Windows 安装包: wails build → 提取版本号 → ISCC 编译
# 用法: powershell -NoProfile -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
# 产物: build\installer\output\AFD-Client-Setup-v<版本>.exe
# 依赖: wails CLI (go\bin\wails.exe) + Inno Setup 6 (ISCC.exe)
#
# 代码签名 (可选): 有签名证书就给 exe 和安装包签名, 没有就跳过并提示 (不阻塞出包)。
#   自签证书: build\signing\New-SigningCert.ps1 创建一次即可 (细节见 signing.ps1)
#   正式证书: 设环境变量 AFD_SIGN_SHA1=<证书指纹>, 流程完全相同

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
Set-Location $repoRoot

# 1) 编译客户端
$wails = Join-Path $env:USERPROFILE 'go\bin\wails.exe'
if (-not (Test-Path $wails)) { $wails = 'wails' }
& $wails build
if ($LASTEXITCODE -ne 0) { throw 'wails build failed' }

# 1b) 代码签名: exe 在打包和压 zip 之前签 (安装包出包后在第 3 步签)。
# 没有证书 → 跳过并提示; 有证书但签不上 → 直接失败, 不让未签名的产物混出去。
. (Join-Path $repoRoot 'build\signing\signing.ps1')
$signCert = Get-AfdSigningCert
if ($signCert) {
    $signtool = Get-AfdSignTool (Join-Path $repoRoot 'build\signing\tools')
    Invoke-AfdSign $signtool $signCert (Join-Path $repoRoot 'build\bin\afd-client.exe')
} else {
    Write-Warning '未找到签名证书, exe 与安装包都不签名 (自签证书: build\signing\New-SigningCert.ps1)'
}

# 2) 版本号取自 app.go (单一事实来源)
$verLine = Select-String -Path (Join-Path $repoRoot 'app.go') -Pattern 'appVersion\s*=\s*"v([^"]+)"'
if (-not $verLine) { throw 'app.go 里找不到 appVersion' }
$ver = $verLine.Matches[0].Groups[1].Value
"version: $ver"

# 3) 定位 ISCC 并编译安装包
$iscc = Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe'
if (-not (Test-Path $iscc)) { $iscc = "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe" }
if (-not (Test-Path $iscc)) { throw 'ISCC.exe not found (winget install JRSoftware.InnoSetup)' }

$isccArgs = @("/DAppVersion=$ver")
if ($signCert -and -not $env:AFD_SIGN_SHA1) {
    # 自签构建 → 安装器带「信任 AFD Client 自签证书」可勾选项 (默认不勾; 正式证书无需)。
    # 公钥同步到仓库文件, 保证与实际签名的证书一致; 路径相对 .iss 所在目录。
    # 值不能带引号: ISCC 的命令行解析不认转义引号, 加了会被拆成两个参数;
    # 预处理器把 /D 的值按普通字符串展开 (指纹含前导 0 也原样, 已实测)。
    $signCert | Export-Certificate -FilePath (Join-Path $repoRoot 'build\signing\afd-client-signing.cer') -Type CERT -Force | Out-Null
    $isccArgs += '/DSignSelfSigned=..\signing\afd-client-signing.cer'
    $isccArgs += '/DSignThumbprint=' + $signCert.Thumbprint
}
& $iscc @isccArgs (Join-Path $PSScriptRoot 'afd-client.iss')
if ($LASTEXITCODE -ne 0) { throw 'ISCC compile failed' }

$out = Join-Path $PSScriptRoot "output\AFD-Client-Setup-v$ver.exe"
if ($signCert) { Invoke-AfdSign $signtool $signCert $out }
"OK $out ($([Math]::Round((Get-Item $out).Length/1MB, 2)) MB)"

# 4) 便携 zip (免安装: 单 exe, 解压即用)
$portable = Join-Path $PSScriptRoot "output\AFD-Client-Portable-v$ver.zip"
Compress-Archive -Force -Path (Join-Path $repoRoot 'build\bin\afd-client.exe') -DestinationPath $portable
"OK $portable ($([Math]::Round((Get-Item $portable).Length/1MB, 2)) MB)"
