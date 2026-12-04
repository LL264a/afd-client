# 换签名证书的操作手册

> 什么时候需要看这份文档: 自签证书 (CN=AFD Client) 到期了, 或者决定换成
> 商业 CA 签发的 OV / EV 证书 (为了用户装机时零弹窗 + SmartScreen 放行)。

## 一、两种证书的差别

| | 自签 (当前) | 商业 CA (OV / EV) |
|---|---|---|
| 成本 | 0 | $129/年 (IV/OV) ~ $359/年 (EV SP) |
| 用户装机 | 需勾「信任证书」选项 → 弹一次「安全警告」 | **零弹窗** (根证书已内置于 Windows) |
| Windows 上显示的签名者 | CN=AFD Client (不受信任) | 你的名字/公司 (受信任) |
| SmartScreen | 会被拦 | EV 立刻放行; OV 靠下载量积累 |
| 私钥存放 | 本机证书库 (不可导出) | HSM / eSigner 云签名 |

## 二、拿到证书后怎么接进来

### 情况 A: 拿到 .pfx 文件 (含私钥)

```powershell
$env:AFD_SIGN_PFX       = 'D:\certs\afd.pfx'
$env:AFD_SIGN_PFX_PASSWORD = '你的密码'
powershell -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
```

出包脚本会自动:
1. 从 pfx 取证书 → 签 exe 和安装包
2. 判断证书是否自签 → **非自签就不挂「信任证书」任务** (装机零弹窗)
3. **出包后把 pfx 从本机证书库移除** (私钥不留在机器上)

接完后**务必做**:
- 把新证书的指纹加进 `engine/authenticode.go` 的 `knownSigners` 列表
- 提交这个改动 (否则新版本自更新时会拒绝自己)

### 情况 B: 证书在硬件 Token 里 (YubiKey / 云 HSM)

```powershell
$env:AFD_SIGN_SHA1 = '<证书指纹>'
powershell -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
```

`signtool` 会提示输入 Token 的 PIN。

### 情况 C: 用 SignPath.io 云签名 (CI 里签)

SignPath 的证书签发时带的是他们自己的 HSM, 私钥不在本地。需要在 CI 里调用
SignPath 的签名 API, 把 `build/signing/signing.ps1` 的 `Invoke-AfdSign` 换成
调该 API (上传待签文件 → 拿回已签名文件)。

## 三、换证书的过渡期 (重要)

**旧版客户端无法自动升级到用新证书签的版本** —— 旧版还不认识新证书的指纹。

原因: `engine/authenticode.go` 的 `knownSigners` 白名单是编译进二进制的,
旧二进制里只有旧指纹。

### 怎么处理

1. **先发布一个过渡版本**: 用**新证书**签, 但 `knownSigners` 同时包含
   旧指纹和新指纹:
   ```go
   var knownSigners = []string{
       "79798B0759D17831E49E962FF7E4C94F0615F9A8", // 旧: 自签 CN=AFD Client
       "<新证书的指纹>",                            // 新: 商业 CA 签的
   }
   ```
2. **release 说明里写清**: 「本版本更换了签名证书, 需手动下载安装一次;
   安装后即可继续自动升级」
3. 过渡版本之后的所有版本, `knownSigners` 保持包含两个指纹 (或至少包含当前
   正在用的那个), 自动升级就恢复正常了。

这和 Chrome / Firefox 更换签名证书时的处理方式一样 —— 一次手动升级,
之后无感。

## 四、换证书后的检查清单

- [ ] `Get-AuthenticodeSignature build\bin\afd-client.exe` → Status=Valid
- [ ] 文件属性 → 数字签名 → 显示新证书的发布者, 状态「有效」
- [ ] 装到一台**干净**的机器上, 不应出现任何证书授权弹窗
- [ ] 新指纹已加入 `knownSigners` 并提交
- [ ] 旧版本用户已告知需要手动升级一次
- [ ] 在另一台机器上跑一遍「检查更新」→ 下载 → 验签 → 替换 (确认新证书能被识别)

## 五、常见问题

**Q: 装的时候还是有弹窗?**
A: 检查证书是不是真自签。`build/signing/signing.ps1` 的 `Test-AfdSelfSigned`
按 `Issuer == Subject` 判断; 商业 CA 签的证书一定是非自签, 不会挂信任任务。

**Q: 出包时提示「未找到签名证书」?**
A: `AFD_SIGN_PFX` 路径不对, 或 `AFD_SIGN_PFX_PASSWORD` 没设。

**Q: 自更新报「签名者不是已知发行者」?**
A: 新证书的指纹没加进 `knownSigners`。加进去重新出包。

**Q: 换了证书后旧版升不了?**
A: 这是预期行为, 见第三节 —— 需要一次手动升级。
