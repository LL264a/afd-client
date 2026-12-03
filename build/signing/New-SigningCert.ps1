# New-SigningCert.ps1 — 一次性创建 AFD 客户端的自签代码签名证书。
#
# 用法: powershell -NoProfile -ExecutionPolicy Bypass -File build\signing\New-SigningCert.ps1
#
#   - 证书建在「当前用户 → 个人」证书库, 私钥不可导出 (只存在于这台机器的这个
#     用户下, 换机器/重装系统就重新建一张; 自签证书本来就不跨机器)。
#   - 公钥导出到同目录 afd-client-signing.cer (入库, 不含私钥) —— 别的机器用
#     Trust-SigningCert.ps1 导入它才会信任这个签名。
#   - 幂等: 已有同主题且未过期的证书直接复用, 不重复创建。
#
# 自签证书只被导入过 .cer 的机器信任。SmartScreen / 智能应用控制不认它 ——
# 要解决那两个只能用公共 CA 或微软签发的证书, 到时把指纹填进环境变量
# AFD_SIGN_SHA1 即可复用同一条签名流程, 本脚本可以不再用。

param(
    [string]$Subject = 'CN=AFD Client',
    [int]$Years = 10
)
$ErrorActionPreference = 'Stop'

$cert = Get-ChildItem Cert:\CurrentUser\My |
    Where-Object { $_.Subject -eq $Subject -and $_.HasPrivateKey -and $_.NotAfter -gt (Get-Date) } |
    Sort-Object NotAfter -Descending | Select-Object -First 1
if ($cert) {
    "已存在, 直接复用: $($cert.Thumbprint)  $($cert.Subject)  (有效期至 $($cert.NotAfter.ToString('yyyy-MM-dd')))"
} else {
    $cert = New-SelfSignedCertificate `
        -Type CodeSigningCert `
        -Subject $Subject `
        -FriendlyName 'AFD Client Code Signing' `
        -KeyUsage DigitalSignature `
        -KeyExportPolicy NonExportable `
        -KeyLength 3072 `
        -HashAlgorithm SHA256 `
        -CertStoreLocation 'Cert:\CurrentUser\My' `
        -NotAfter (Get-Date).AddYears($Years)
    "已创建: $($cert.Thumbprint)  $($cert.Subject)  (有效期至 $($cert.NotAfter.ToString('yyyy-MM-dd')))"
}

$cer = Join-Path $PSScriptRoot 'afd-client-signing.cer'
$cert | Export-Certificate -FilePath $cer -Type CERT -Force | Out-Null
"公钥已导出: $cer"
""
"下一步 (可选): 让这台机器信任这个签名"
"  powershell -NoProfile -ExecutionPolicy Bypass -File build\signing\Trust-SigningCert.ps1"
