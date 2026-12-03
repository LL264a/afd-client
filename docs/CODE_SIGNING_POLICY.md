# Code signing policy

**Free code signing provided by SignPath.io, certificate by SignPath Foundation**

AFD 客户端 (afd-client) 的代码签名由 SignPath Foundation 提供。

## 什么会被签名

- `afd-client-windows.exe` —— 免安装单文件 (客户端「检查更新」下载的就是它)
- `AFD-Client-Setup-v<version>.exe` —— Inno Setup 6 安装包
- `AFD-Client-Portable-v<version>.zip` —— 便携包

签名只覆盖 **我们自己仓库源码构建出的产物**。任何上游项目的二进制 (例如 Go 运行时、
WebView2 引导器) 只作为未签名组件**包含在**安装包里, 不会被单独签名。

## 谁可以批准签名

| 角色 | 成员 | 权限 |
|---|---|---|
| Committers / Authors | 仓库 `master` 分支的 committers | 可直接修改源码 (含构建脚本与 CI 配置) |
| Reviewers | 仓库 owners | 审阅非 committer 提交的改动 |
| Approvers | 仓库 owners | 批准某次 release 的签名请求 |

仓库地址: https://git.ll264a.cn/ll264/afd-client

## 发布流程

1. 改动经 reviewer 审阅后合入 `master`。
2. CI 从 `master` 构建产物 (构建脚本与 CI 配置本身也在仓库中, 属源码的一部分)。
3. 发布由 approver 批准, 签名请求在 SignPath.io 上执行 —— **每次签名都需要人工批准**。
4. 带签名的产物发布到 Gitea release。

## 隐私

隐私政策见 [PRIVACY.md](../PRIVACY.md)。

摘要: 本程序不会把任何信息传输到其他网络系统, 除非是用户明确配置的 AFD 服务器、
用户主动发起的直链下载, 或用户主动点击的「检查更新」。

## 报告

如认为某个带 SignPath Foundation 签名的产物违反本政策 (尤其是被签名的软件含恶意
或潜在不需要的程序), 请联系 support@signpath.io, 并附简要说明与证据。
我们会核实、联系项目团队并采取相应措施, 包括在必要时吊销本项目的证书。
