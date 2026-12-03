# SignPath Foundation 申请材料（代码签名）

> 这份文档是给**审核人看**的项目说明，用来申请 [SignPath Foundation](https://signpath.io/)
> 的**免费代码签名证书**。填申请表单时逐项照抄。
>
> 目的：拿到一张 **EV 级别的公共信任证书**（SignPath 出钱向 CA 采购后免费发给
> 通过审核的开源项目）。这样用户安装 afd-client 时**不需要导入任何证书、不弹任何
> 授权框**，签名显示为受信任的发布者。

---

## 1. 项目基本信息

| 项 | 值 |
|---|---|
| 项目名 | **AFD Client** (afd-client) |
| 仓库 | https://git.ll264a.cn/ll264/afd-client |
| 主分支 | `master` |
| 许可证 | **MIT** (见仓库根目录 `LICENSE`) — OSI 认可 |
| 版权 | Copyright (c) 2026 ll264 |
| 语言 | Go (后端/引擎) + 原生 JS/CSS (前端，无框架) |
| 平台 | Windows x64 (主), 代码本身跨平台 |
| 首次公开 | 2026 年 |

## 2. 项目描述（表单 "Project description" 字段可直接粘贴）

```
AFD Client is the official desktop client for the AFD multi-node download panel.

It is a multi-source downloader: when the same file exists on several nodes of
an AFD cluster, the client splits the file into chunks and downloads the chunks
concurrently from multiple nodes via the panel's 302 scheduling endpoint, with
real-time per-source throughput breakdown. Without logging in it works as a
plain multi-threaded downloader for any HTTP(S) direct link (8MB segmenting +
worker pool).

The client is written in Go with a Wails v2 (WebView2) desktop shell. The
engine is pure Go standard library except for the embedded BitTorrent engine
(anacrolix/torrent). The UI is dependency-free vanilla JS/CSS.

All release artifacts are published as Gitea releases and the client has a
built-in "check for updates" flow that downloads and *verifies the Authenticode
signature* of the new build before offering it for replacement.
```

## 3. 为什么值得签（表单 "Why should this project be signed" 字段）

```
AFD Client is distributed as a desktop installer to end users on Windows 11.
Without a trusted code signing certificate, Windows Smart App Control and
SmartScreen block or heavily warn on the installer, and the installer itself
would have to ask users to manually import a root certificate into their
trusted store - a confusing and alarming experience for non-technical users.

The project is self-hosted oriented (it talks to a user's own AFD panel), but
the client itself is intended to be used by anyone, including users who are
not familiar with PKI. A trusted EV signature removes the certificate-import
step entirely and makes Windows show the publisher name on the installer.

The project is licensed under MIT and has a public, non-trivial commit history
(70+ commits) with signed release artifacts and an in-app update mechanism
that verifies Authenticode signatures of downloaded updates.
```

## 4. 构建与产物（表单 "How are artifacts built" 字段）

```
Builds are produced on the maintainer's machine (and reproducible locally):

  wails build                         -> build/bin/afd-client.exe (Windows x64)
  powershell -File build/installer/build-installer.ps1
      -> build/installer/output/AFD-Client-Setup-v<version>.exe   (Inno Setup 6)
      -> build/installer/output/AFD-Client-Portable-v<version>.zip

Toolchain:
  Go 1.26, Wails v2.17.1, Inno Setup 6.7.3, Windows 11 x64

The build script signs both the executable and the installer with
Authenticode (SHA-256 + RFC3161 timestamp) when a signing certificate is
available, and the signing step is a no-op with a warning when it is not.
```

## 5. 提交 SignPath 之前要准备的东西

1. **仓库公开可访问**：SignPath 的审核人需要能 clone / 浏览仓库。
   - 本仓库在自建 Gitea 上；若审核要求 GitHub，可加一个 GitHub 镜像仓库
     （内容一致即可，保留 Gitea 为主）。
2. **LICENSE 已在仓库根目录**（已完成，MIT）。
3. **README 顶部标注许可证**（已完成）。
4. **项目有真实使用迹象**：issue、commit 历史、release。仓库已有 70+ 提交与
   v0.37.2 release。
5. **一个能接收公网邮件的邮箱**（审核结果通知用）。

## 6. 通过之后怎么接进来

SignPath 通过后会提供两种签名方式，我们的链路都能接：

### 方式 A：SignPath 云签名（推荐，私钥不落地）

SignPath 提供一个签名 API，私钥在他们的 HSM 里。做法是把
`build/signing/signing.ps1` 里的 `Invoke-AfdSign` 换成调用该 API：
签名请求上传待签文件 → 拿回已签名文件。

### 方式 B：下载签名证书 + 本地签

SignPath 也可把证书（含私钥，PKCS#12）给你，用 YubiKey / HSM 保存，
本地签。设环境变量即可切换：

```powershell
$env:AFD_SIGN_SHA1 = '<证书指纹>'
powershell -File build\installer\build-installer.ps1
```

**现有脚本已同时支持两种**：有 `AFD_SIGN_SHA1` 就用指定证书，没有就用仓库里的
自签证书（`CN=AFD Client`）。

### 换证书后要做的事

1. 换证书后**安装器的「信任自签证书」任务会自动消失**（`build-installer.ps1`
   只在自签构建时传入 `/DSignSelfSigned`）。
2. 客户端的自更新验签（`engine/authenticode.go`）无需改动：它校验的是
   "签名者与当前客户端同一张证书 **或** 证书链本机可信"，公共 CA 证书走
   后者。
3. 旧的 v0.37.2 release 里的产物是自签的，新版本换证书后不影响历史产物。

## 7. 备选方案（SignPath 再次被拒时）

| 方案 | 成本 | 弹窗 | 说明 |
|---|---|---|---|
| SignPath Foundation | 免费 | 无 | 需审核通过 |
| OV 代码签名证书 (Certum / SSL.com 等) | 约 $70-200/年，个人可申请 | 无 | 走身份核验；SmartScreen 信誉靠下载量 |
| EV 代码签名证书 | 约 $200-400/年 | 无 | 立刻获得 SmartScreen 信誉；需工商/个人实名核验 |
| 维持自签 | 0 | 有一次 | 现状：安装器可选任务，默认不勾 |
