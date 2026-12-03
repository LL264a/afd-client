# Trust-SigningCert.ps1 — 让「当前这台机器的当前用户」信任 AFD 客户端的自签签名。
#
# 用法:
#   导入信任: powershell -NoProfile -ExecutionPolicy Bypass -File build\signing\Trust-SigningCert.ps1
#   撤销信任: powershell -NoProfile -ExecutionPolicy Bypass -File build\signing\Trust-SigningCert.ps1 -Undo
#
# 做了什么: 把同目录的 afd-client-signing.cer (只有公钥, 不含私钥) 导入两个
# 当前用户级的证书库 —— 「受信任的根证书颁发机构」(证书链能验证通过) 和
# 「受信任的发布者」(发布者不再显示为未知)。都是用户级, 不需要管理员。
#
# 会弹系统对话框: 导入根证书时 Windows 会弹「安全警告」, 让你核对指纹后点
# 「是(Y)」—— 这是系统的正常确认步骤, 脚本会停在对话框上等你; 点「否(N)」
# 则不建立信任 (脚本报错退出), 其他功能不受影响。
#
# 这意味着什么: 以后凡是这张证书签出来的程序, 这台机器都会当作来自「AFD Client」
# 的可信发布者。所以只在你自己控制的机器上运行, 并且只导入你确认来源的 .cer。
# 导入后本机上看文件属性 → 数字签名, 状态才是「有效」。
# 不改变 SmartScreen / 智能应用控制的判断 (它们不看本机自签的信任)。

param([switch]$Undo)
$ErrorActionPreference = 'Stop'

$cer = Join-Path $PSScriptRoot 'afd-client-signing.cer'
if (-not (Test-Path $cer)) { throw "找不到 $cer (先运行 New-SigningCert.ps1)" }
$thumb = (New-Object System.Security.Cryptography.X509Certificates.X509Certificate2 $cer).Thumbprint
$stores = @('Cert:\CurrentUser\Root', 'Cert:\CurrentUser\TrustedPublisher')

if ($Undo) {
    foreach ($s in $stores) {
        Get-ChildItem $s | Where-Object { $_.Thumbprint -eq $thumb } | Remove-Item
    }
    "已撤销信任: $thumb"
    return
}

try {
    foreach ($s in $stores) {
        if (-not (Get-ChildItem $s | Where-Object { $_.Thumbprint -eq $thumb })) {
            Import-Certificate -FilePath $cer -CertStoreLocation $s | Out-Null
        }
    }
} catch {
    throw "没有建立信任 (对话框点了「否」, 或导入失败): $($_.Exception.Message)"
}
"已信任: $thumb (当前用户级: 受信任的根证书颁发机构 + 受信任的发布者)"
