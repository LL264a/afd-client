# 贡献指南

感谢参与 AFD 客户端 (afd-client)。

## 仓库

| 平台 | 地址 | 说明 |
|---|---|---|
| **主仓库** | https://git.ll264a.cn/ll264/afd-client | issue 与 PR 在这里提 |
| GitHub 镜像 | https://github.com/LL264a/afd-client | 只读镜像, 用于公开访问与代码托管徽章 |

## 开发

```bash
# 依赖: Go 1.26 + wails CLI
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1

wails build              # → build/bin/afd-client.exe
go test ./engine/        # 引擎单测
node frontend/guest_task_render_test.js   # 前端契约测试
```

出安装包:

```bash
powershell -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
```

## 团队角色

代码签名需要明确的角色划分 (见 [docs/CODE_SIGNING_POLICY.md](docs/CODE_SIGNING_POLICY.md)):

| 角色 | 权限 | 谁能担任 |
|---|---|---|
| **Author** | 可直接提交改动 (含构建脚本与 CI 配置) | 仓库 committers |
| **Reviewer** | 审阅非 committer 提交的改动 | 仓库 owners |
| **Approver** | 批准某次 release 的签名请求 | 仓库 owners |

**构建脚本与 CI 配置的改动需要 Reviewer 审阅** —— 签名验证的是「二进制由这份源码构建而来」,
构建链路的任何改动都直接影响签名的可信度。

## 提交约定

- 一个提交只做一件事, 提交信息首行用 `feat:` / `fix:` / `docs:` / `test:` / `chore:` / `refactor:`
- 影响行为的改动要同步更新 README
- 新增功能同步更新 `docs/` 下的相关文档

## 签名

- 发布的产物由 SignPath Foundation 签发, **每次签名需要 Approver 人工批准**
- 不要提交私钥、证书文件 (`.pfx` / `.p12`) 或任何凭据
- 公钥证书 `build/signing/afd-client-signing.cer` 可以入库 (不含私钥)

## 报告安全问题

请**不要**用公开 issue 报告安全漏洞。发邮件给维护者, 我们会先修复再披露。
