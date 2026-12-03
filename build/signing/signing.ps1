# signing.ps1 — AFD 客户端代码签名辅助函数 (供 build-installer.ps1 dot-source)。
#
# 签名工具: signtool.exe (微软官方, Windows SDK 的一部分)。本机没装 SDK 时从
# nuget.org 下载微软发布的 Microsoft.Windows.SDK.BuildTools 包, 只取里面的
# signtool.exe 放到 build\signing\tools\ (已 gitignore)。用前校验它自己的数字
# 签名必须是「Microsoft Corporation」且状态 Valid, 否则删除并报错。
#
# 证书: 优先用环境变量 AFD_SIGN_SHA1 指定的证书指纹 (以后换正式证书只改这里);
# 没指定则在当前用户证书库里找自签证书 (CN=AFD Client, 见 New-SigningCert.ps1)。
#
# 自签证书只被导入过 afd-client-signing.cer 的机器信任 (见 Trust-SigningCert.ps1)。
# 它给的是完整性校验 (文件未被篡改) 和一条已打通的签名流程; 不解决 SmartScreen /
# 智能应用控制对陌生程序的拦截 —— 那只认公共 CA / 微软签发的证书。

$script:AfdSignSubject = 'CN=AFD Client'
$script:AfdSdkBuildToolsVersion = '10.0.28000.3231'
$script:AfdTimestampServers = @('http://timestamp.digicert.com', 'http://timestamp.sectigo.com')

# Get-AfdSigningCert: 签名用证书 (X509Certificate2); 自签证书不存在时返回 $null。
function Get-AfdSigningCert {
    $mine = Get-ChildItem Cert:\CurrentUser\My |
        Where-Object { $_.HasPrivateKey -and $_.NotAfter -gt (Get-Date) }
    if ($env:AFD_SIGN_SHA1) {
        $c = $mine | Where-Object { $_.Thumbprint -eq $env:AFD_SIGN_SHA1 } | Select-Object -First 1
        if (-not $c) { throw "AFD_SIGN_SHA1=$($env:AFD_SIGN_SHA1) 在当前用户证书库里找不到 (或没有私钥/已过期)" }
        return $c
    }
    # EKU 按 OID 判断 (友好名随系统语言变)。不能读 EnhancedKeyUsageList 的
    # ObjectId.Value —— 那里的 Oid 是按友好名建的, Value 为空 (本机实测);
    # 取 EKU 扩展本身, Format 输出里一定带点分 OID。
    return $mine |
        Where-Object {
            $_.Subject -eq $script:AfdSignSubject -and
            ($_.Extensions | Where-Object { $_.Oid.Value -eq '2.5.29.37' -and $_.Format($false) -match '1\.3\.6\.1\.5\.5\.7\.3\.3' })
        } |
        Sort-Object NotAfter -Descending | Select-Object -First 1
}

# Test-AfdSignTool: 这个 signtool.exe 是不是微软签名且校验通过。
function Test-AfdSignTool {
    param([string]$Path)
    if (-not (Test-Path $Path)) { return $false }
    $sig = Get-AuthenticodeSignature $Path
    return ($sig.Status -eq 'Valid' -and $sig.SignerCertificate -and $sig.SignerCertificate.Subject -match 'O=Microsoft Corporation')
}

# Get-AfdSignTool: signtool.exe 的完整路径。查找顺序: PATH → 已装的 Windows SDK →
# 之前下载到 $ToolsDir 的 → 现在下载并校验。
function Get-AfdSignTool {
    param([Parameter(Mandatory = $true)][string]$ToolsDir)

    $onPath = Get-Command signtool.exe -ErrorAction SilentlyContinue
    if ($onPath) { return $onPath.Source }

    $kits = Join-Path ${env:ProgramFiles(x86)} 'Windows Kits\10\bin'
    $sdk = Get-ChildItem $kits -Directory -ErrorAction SilentlyContinue |
        ForEach-Object { Join-Path $_.FullName 'x64\signtool.exe' } |
        Where-Object { Test-Path $_ } |
        Sort-Object { try { [version](Split-Path (Split-Path $_ -Parent) -Leaf) } catch { [version]'0.0' } } -Descending |
        Select-Object -First 1
    if ($sdk) { return $sdk }

    $local = Join-Path $ToolsDir 'signtool.exe'
    if (Test-AfdSignTool $local) { return $local }

    New-Item -ItemType Directory -Force -Path $ToolsDir | Out-Null
    $ver = $script:AfdSdkBuildToolsVersion
    $pkg = Join-Path $ToolsDir "Microsoft.Windows.SDK.BuildTools.$ver.nupkg"
    $url = "https://api.nuget.org/v3-flatcontainer/microsoft.windows.sdk.buildtools/$ver/microsoft.windows.sdk.buildtools.$ver.nupkg"
    Write-Host "下载签名工具 (微软官方 SDK 构建工具包 $ver, 约 30MB)..."
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -Uri $url -OutFile $pkg -UseBasicParsing
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $zip = [IO.Compression.ZipFile]::OpenRead($pkg)
    try {
        $entry = $zip.Entries | Where-Object { $_.FullName -match '^bin/[^/]+/x64/signtool\.exe$' } | Select-Object -First 1
        if (-not $entry) { throw "构建工具包里没有 x64\signtool.exe" }
        [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $local, $true)
    } finally {
        $zip.Dispose()
        Remove-Item $pkg -Force -ErrorAction SilentlyContinue
    }
    if (-not (Test-AfdSignTool $local)) {
        Remove-Item $local -Force -ErrorAction SilentlyContinue
        throw '下载到的 signtool.exe 微软签名校验失败, 已删除'
    }
    return $local
}

# Invoke-AfdSign: 给一个 PE 文件 (.exe) 签名 (SHA256 + RFC3161 时间戳)。
# 时间戳服务器都连不上时去掉时间戳重签 (自签证书有效期长, 没时间戳也能用)。
function Invoke-AfdSign {
    param(
        [Parameter(Mandatory = $true)][string]$Tool,
        [Parameter(Mandatory = $true)][System.Security.Cryptography.X509Certificates.X509Certificate2]$Cert,
        [Parameter(Mandatory = $true)][string]$Path
    )
    if (-not (Test-Path $Path)) { throw "签名对象不存在: $Path" }
    # 原生命令写 stderr 在 EAP=Stop 下会被当成终止错误 —— 函数内单独放宽
    $ErrorActionPreference = 'Continue'
    $lastErr = ''
    foreach ($tsa in $script:AfdTimestampServers) {
        $out = & $Tool sign /fd SHA256 /td SHA256 /tr $tsa /sha1 $Cert.Thumbprint $Path 2>&1 | ForEach-Object { "$_" }
        if ($LASTEXITCODE -eq 0) {
            Write-Host "已签名: $Path ($($Cert.Subject), 时间戳 $tsa)"
            return
        }
        $lastErr = ($out -join "`n").Trim()
    }
    $out = & $Tool sign /fd SHA256 /sha1 $Cert.Thumbprint $Path 2>&1 | ForEach-Object { "$_" }
    if ($LASTEXITCODE -eq 0) {
        Write-Warning "已签名, 但时间戳服务器不可达, 本次未加时间戳: $Path"
        return
    }
    throw "签名失败: $Path`n$lastErr`n$(($out -join "`n").Trim())"
}
