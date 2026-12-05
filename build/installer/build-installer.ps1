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

# 0) 前端语法检查 —— app.js 是手工维护的单文件, 一次手滑 (比如注释吞掉
# 下一行的函数声明) 就能让整个界面挂掉, 而 wails build 不检查 JS 语法。
# node --check 只做语法分析, 不执行代码。
$appJs = Join-Path $repoRoot 'frontend\dist\app.js'
if (Get-Command node -ErrorAction SilentlyContinue) {
    & node --check $appJs
    if ($LASTEXITCODE -ne 0) { throw 'frontend/dist/app.js 语法错误 (node --check), 已中止出包' }
} else {
    Write-Warning '没装 node, 跳过前端语法检查'
}

# 1) 编译客户端
$wails = Join-Path $env:USERPROFILE 'go\bin\wails.exe'
if (-not (Test-Path $wails)) { $wails = 'wails' }
& $wails build
if ($LASTEXITCODE -ne 0) { throw 'wails build failed' }

# 1b) 代码签名: exe 在打包和压 zip 之前签 (安装包出包后在第 3 步签)。
# 没有证书 → 跳过并提示; 有证书但签不上 → 直接失败, 不让未签名的产物混出去。
#
# 证书来源 (见 build\signing\signing.ps1):
#   AFD_SIGN_PFX (+ AFD_SIGN_PFX_PASSWORD) → 用 .pfx 文件签 (SignPath / 商业 CA 发下来的)
#   AFD_SIGN_SHA1                          → 用证书库里该指纹的证书 (硬件 token 上的 EV 证书)
#   都没有                                  → 用仓库里的自签证书 CN=AFD Client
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
if (-not $iscc -or -not (Test-Path $iscc)) { throw 'ISCC.exe not found (winget install JRSoftware.InnoSetup)' }

$isccArgs = @("/DAppVersion=$ver")
# 「信任证书」任务只对自签证书有意义 —— 公共 CA 签发的证书本来就被系统信任,
# 装的时候不需要用户导入任何东西, 也就没有那个「安全警告」弹窗。
# 按证书本身判断 (Issuer == Subject), 而不是猜用了哪种来源。
$selfSigned = ($signCert -and (Test-AfdSelfSigned $signCert))
if ($selfSigned) {
    # 公钥同步到仓库文件, 保证与实际签名的证书一致; 路径相对 .iss 所在目录。
    # 值不能带引号: ISCC 的命令行解析不认转义引号, 加了会被拆成两个参数;
    # 预处理器把 /D 的值按普通字符串展开 (指纹含前导 0 也原样, 已实测)。
    $signCert | Export-Certificate -FilePath (Join-Path $repoRoot 'build\signing\afd-client-signing.cer') -Type CERT -Force | Out-Null
    $isccArgs += '/DSignSelfSigned=..\signing\afd-client-signing.cer'
    $isccArgs += '/DSignThumbprint=' + $signCert.Thumbprint
} elseif ($signCert) {
    "签名证书: $($signCert.Subject) — 非自签, 安装器不挂「信任证书」任务"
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

# 5) 清理: PFX 方式签完就把证书从本机证书库摘掉 (私钥不留)
Remove-AfdImportedPfx
