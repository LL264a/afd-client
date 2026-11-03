# AFD 客户端 (afd-client)

AFD 集群面板的官方桌面客户端 —— **多源下载器** (Wails v2 + WebView2)。

对接 [AFD 面板](https://git.ll264a.cn/ll264/afd) 的多节点 302 调度端点 (v3.19.77+):
同一个文件在集群多台节点各有一份时, 客户端把文件切成分段并发拉取, 每段独立
请求调度入口 → 自动从多台节点同时供流, 实时统计每个来源的供流占比。

**不登录 = 普通下载器**: 粘贴任意 HTTP(S) 直链即可分段下载, 界面与引擎零
集群信息; 在设置里连上 AFD 服务器后, 服务器下载根 (含子目录) 的文件会成为一个
下载源, 同名文件在多台服务器上都存在时自动合并成多源并发任务。

## 功能

- **游客直链下载** — 任意 HTTP(S) 链接, 8MB 分段 + 并发 worker 池
- **多源并发** — 同一文件在多台服务器 → 分段按"已供字节最少优先"摊给各源;
  单源故障自动切换到下一个源, 源健康度 (降级/停用) 实时可见
- **集群文件库** — 浏览各服务器下载根与子目录, 同名文件跨服务器合并成一条,
  点「多源下载」即按服务器数量并发拉取
- **断点续传** — `*.afdstate.json` 记录分段状态; 重启客户端后任务自动恢复
  (暂停态), 点「继续」接着下
- **自适应拆段** — 服务器写超时 (AFD 面板 60s) 下大段在慢链路上永远传不完;
  遇到传输中断自动把段二分重试 (拆到 256KB 为止), 一次踩坑后面不再踩
- **分段校验** — 只认 206 + `Content-Range`, 起点不符一律拒收;
  服务器不支持 Range 时自动降级为单流下载 (绝不写坏文件)
- **真实设置** — 下载目录 (原生目录对话框)、同时下载任务数、分段大小
- **会话分层** — 账号密码登录换取 7 天 `afd_session`; 401 自动判会话过期

## 使用

下载 → 启动 `afd-client.exe` (Windows)。

- **游客**: 「新建任务」粘贴直链 → 下载。
- **集群**: 设置 → 服务器 → 填面板地址/账号/密码 → 「连接」→ 侧栏出现「文件库」
  → 浏览目录 → 点「多源下载」。

配置 `%USERPROFILE%\.afd-client.json` (权限 0600, 含会话 cookie —— 等同于已登录):

```json
{
  "servers": [
    {"url": "https://afd.ll264a.xin", "user": "admin", "cookie": "afd_session=...", "token": "..."}
  ],
  "download_dir": "E:\\Download",
  "max_concurrent": 2,
  "chunk_mb": 8
}
```

任务清单 `%USERPROFILE%\afd-client-tasks.json`: 记源地址 (不含凭证) 与断点位置,
恢复时按服务器地址重新挂会话凭证。

## 构建

```bash
# 需要 wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1)
wails build          # → build/bin/afd-client.exe
# 或纯 Go (无图标/清单):
go build -o afd-client.exe .
```

后端纯 Go 标准库 + Wails 运行时, 零第三方依赖。

## 测试

```bash
go test ./engine/            # 引擎单测 (登录契约 / 分段 / 续传 / 降级 / 调度)
node frontend/guest_task_render_test.js   # 前端渲染契约
```

## 协议支持

| 协议 | 状态 |
|---|---|
| HTTP(S) 多源分段 (AFD 集群 + 任意直链) | ✅ |
| BT / 磁力 (内嵌引擎) | 规划中 |
| FTP / SFTP | 规划中 |

## Roadmap

- [ ] 内嵌 BT 引擎 (anacrolix/torrent), 磁力/BT 任务与 HTTP 统一队列
- [ ] 托盘常驻 (进度窗 / 完成通知 / 右键菜单)
- [ ] 文件库搜索 (跨服务器按文件名/大小过滤)
- [ ] 校验和复核 (SHA-256 落盘后校验)
