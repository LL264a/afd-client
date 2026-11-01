# AFD 客户端 (afd-client)

AFD 集群面板的官方命令行客户端 — **多协议多源下载器**。

对接 [AFD 面板](https://git.ll264a.cn/ll264/afd) 的多节点 302 调度端点 (v3.19.77+):
同一文件在集群多台节点各一份, 客户端把文件切成分段并发拉取, 每段独立
请求调度入口 → 自动从多台节点同时供流, 实时统计每个节点的供流占比。

## 功能

- `nodes` — 探测全部配置节点 (版本 / 连通性)
- `list` — 列出集群下载根文件
- `get`  — 多源分段下载:
  - 8MB 分段, 每段独立走调度 (新请求 → 新 302 → 可能不同节点)
  - 并发 worker 池, 聚合多节点带宽
  - 断点续传 (`*.afdstate.json` 记录分段状态)
  - 实时进度: 总速 + 各节点供流字节数 / 段数
  - 可选本地 SHA-256 复核

## 用法

```bash
afd-client nodes
afd-client list
afd-client get "<文件名>" -o "E:\Download\文件.mp4" -c 8 --sha256
```

配置 `%USERPROFILE%\.afd-client.json` (权限 0600, token 不入库):

```json
{ "nodes": [
  {"name": "SZ", "url": "https://afd.ll264a.xin", "token": "<面板 token>"},
  {"name": "HK", "url": "https://afd.ll264a.xyz", "token": "<面板 token>"}
] }
```

## 构建

```bash
go build -o afd-client.exe .
# Linux:
GOOS=linux go build -o afd-client .
```

纯 Go 标准库, 零第三方依赖。

## 协议支持

| 协议 | 状态 |
|---|---|
| HTTP 多源调度 (AFD 集群) | ✅ |
| BT / 磁力 (内嵌引擎) | 规划中 |
| FTP / SFTP | 规划中 |

## Roadmap

- [ ] 内嵌 BT 引擎 (anacrolix/torrent), 磁力/BT 任务与 HTTP 统一队列
- [ ] 托盘 GUI (进度窗 / 完成通知 / 右键菜单)
- [ ] FTP / SFTP 断点续传
- [ ] 集群文件库浏览 (子目录 / 搜索)
