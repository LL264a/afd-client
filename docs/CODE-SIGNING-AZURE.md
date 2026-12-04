# Azure Artifact Signing 可行性评估 (结论: 不可用)

> 用户询问「微软自己说 $10/月, 有公司就能用吗?」—— 这是微软自家服务, 理论上
> 最划算。本文是 2026-12-05 基于微软官方文档的完整核实结果。
>
> **一句话结论: 中国不可用 (个人和组织都不行), 且即使可用也会打破我们现有的
> 自更新验签逻辑。**

---

## 一、它是什么

[Azure Artifact Signing](https://learn.microsoft.com/en-us/azure/artifact-signing/)
(原名 Trusted Signing) 是微软托管的代码签名服务:

- 公信模式 (Public Trust) 的证书由 **`Microsoft Identity Verification Root
  Certificate Authority 2020`** 签发 —— 这个根在 **Microsoft Root Certificate
  Program** 里 → **Windows 默认受信**
- 免硬件 token, 签进 CI/CD (GitHub Actions / Azure DevOps 等)
- 微软官方推荐的非商店分发方案

## 二、致命限制 1: 中国不在支持列表

官方原文 (quickstart.md, Prerequisites):

> Public Trust 证书仅提供给位于**美国、加拿大、欧盟、英国、澳大利亚、新西兰、
> 日本、韩国、新加坡、瑞士、挪威、以色列**的组织。
> **个人开发者必须位于美国或加拿大。**

**中国不在列表内 → 个人和组织都用不了。**

唯一的例外是 **Private Trust** 模式, 但那个根不在 Windows 默认信任库里, 装机
照样要手动导入证书 —— 跟自签没区别, 没有意义。

## 三、致命限制 2: 证书 72 小时有效期, 指纹天天变

官方原文 (concept-certificate-management.md):

> Artifact Signing 证书**每天续期, 有效期只有 72 小时**。在这种短周期证书上,
> 把信任固定到某张证书的公钥或指纹上**是不持久的**。

**这会直接打破我们现在的自更新验签逻辑**:

我们 `engine/authenticode.go` 的放行条件是「签名者指纹在 `knownSigners`
白名单里」或「与当前客户端同一张证书」。而这张证书**每天换一张、指纹天天变**,
白名单永远追不上。

微软给的解法是用**自定义 EKU** 作为跨续期的稳定标识:

- 公信证书都含 `1.3.6.1.4.1.311.97.1.0` (标识是 Artifact Signing 公信证书)
- 每个证书配置文件有**专属 EKU**: `1.3.6.1.4.1.311.97.<唯一值>`
- 这个 EKU 在证书配置文件存活期内不变, 可作为稳定的信任锚

**如果将来要用 Azure Artifact Signing, 我们的验签逻辑必须改成校验
「签名者证书含指定的 profile EKU」而不是「指纹匹配」。** 这是可行的, 但需要
改造 `engine/authenticode.go` 的决策逻辑 (指纹 → EKU 白名单)。

## 四、其他要点

| 项 | 情况 |
|---|---|
| 定价 | 约 $9.99/月 (微软文档数字) |
| 证书有效期 | **72 小时**, 每天自动续期 |
| 吊销粒度 | 可精确吊销「某一天签的某个文件」, 不影响其他 |
| 身份验证 | 组织需法人实体证明; 个人需政府签发的证件 + 账单地址与证件一致 |
| 前置条件 | Microsoft Entra 租户 + Azure 订阅 + 注册 `Microsoft.CodeSigning` 资源提供程序 |
| 有效期续签 | 身份验证有有效期, 到期不续签 → 证书续签停止 → 签名全部中断 |
| 时间戳 | 证书过期后签名依然有效 (靠 countersignature) |

## 五、结论与建议

**不可用于当前场景** (中国)。所以维持现状:

- **自签** (零成本) —— 已在用, 已打磨干净
- 若将来要公开分发且必须零弹窗, 现实选择仍是 **SSL.com IV** ($129/年) 或
  **沃通标准代码签名证书** (¥3588/年, 根证书是 DigiCert 的, Windows 受信)

**如果哪天真用上 Azure Artifact Signing** (比如以后有了美国/加拿大主体, 或
微软放开区域限制), 需要做的改造:

1. `engine/authenticode.go`: `knownSigners` 从「证书指纹列表」改成
   「允许的 profile EKU 列表」
2. 出包脚本: 签名要走 Azure CLI / Key Vault, 不是本地 signtool
3. 注意证书 72 小时有效期 → 验签不能依赖指纹
