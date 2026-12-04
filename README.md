# AFD 客户端 (afd-client)

[![CI](https://github.com/LL264a/afd-client/actions/workflows/build.yml/badge.svg)](https://github.com/LL264a/afd-client/actions/workflows/build.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/LL264a/afd-client?label=%E6%9C%80%E6%96%B0%E7%89%88)](https://github.com/LL264a/afd-client/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078D4?logo=windows)](https://learn.microsoft.com/windows/)

**⬇️ 下载**: [Releases 页面](https://github.com/LL264a/afd-client/releases/latest)
（安装包 / 免安装单文件 / 便携包）· 主仓库: [git.ll264a.cn](https://git.ll264a.cn/ll264/afd-client)

AFD 集群面板的官方桌面客户端 —— **多源下载器** (Wails v2 + WebView2)。

对接 [AFD 面板](https://git.ll264a.cn/ll264/afd) 的多节点 302 调度端点 (v3.19.77+):
同一个文件在集群多台节点各有一份时, 客户端把文件切成分段并发拉取, 每段独立
请求调度入口 → 自动从多台节点同时供流, 实时统计每个来源的供流占比。

**不登录 = 普通下载器**: 粘贴任意 HTTP(S) 直链即可分段下载, 界面与引擎零
集群信息; 在设置里连上 AFD 服务器后, 服务器下载根 (含子目录) 的文件会成为一个
下载源, 同名文件在多台服务器上都存在时自动合并成多源并发任务。

许可证: [MIT](LICENSE) (可自由使用/商用/闭源集成) · 隐私政策: [PRIVACY.md](PRIVACY.md) · 贡献指南: [CONTRIBUTING.md](CONTRIBUTING.md)

## Code signing policy

**Free code signing provided by SignPath.io, certificate by SignPath Foundation**

代码签名的审批流程、签名范围与团队角色见
[docs/CODE_SIGNING_POLICY.md](docs/CODE_SIGNING_POLICY.md)。

## 功能

- **游客直链下载** — 任意 HTTP(S) 链接, 8MB 分段 + 并发 worker 池
- **多源并发** — 同一文件在多台服务器 → 分段按"已供字节最少优先"摊给各源;
  单源故障自动切换到下一个源, 源健康度 (降级/停用) 实时可见
- **集群文件库** — 浏览各服务器下载根与子目录, 同名文件跨服务器合并成一条,
  点「多源下载」即按服务器数量并发拉取; 支持本目录内搜索。
  **两层显示** (v0.14.3): "服务器文件"与"本地文件"分开两组 —— 本地存在但
  服务器未收录的文件 (直链下载等) 单独成组, 带「打开文件」按钮
- **跨节点 302 调度** — 跟随面板的 302 跳到集群节点 (签名 URL 放行,
  Range 头跨跳转保留), 分段自然摊到多台节点
- **断点续传** — `*.afdstate.json` 记录分段状态; 重启客户端后任务自动恢复
  (暂停态), 点「继续」接着下
- **自适应拆段** — 服务器写超时 (AFD 面板 60s) 下大段在慢链路上永远传不完;
  遇到传输中断自动把段二分重试 (拆到 256KB 为止), 一次踩坑后面不再踩
- **分段校验** — 只认 206 + `Content-Range`, 起点不符一律拒收;
  服务器不支持 Range 时自动降级为单流下载 (绝不写坏文件)
- **托盘常驻** (v0.10.0) — 点窗口 × 询问「放到托盘 / 关闭」(可勾选"不再询问"),
  缩到托盘后下载继续; 托盘菜单: 打开/暂停全部/继续全部/退出,
  图标下载中=彩色、空闲=灰色, tooltip 实时显示速度; 双击托盘唤回窗口;
  重复双击 exe 不再开第二个实例, 而是唤起已有窗口
- **全局限速** (v0.10.0) — 令牌桶 (移植自服务端), 设置 MB/s 上限立即生效
- **SHA-256 完整性校验** (v0.10.0) — 下载完成后后台流式计算指纹, 详情页可
  复制比对; **指纹校验闭环** (v0.16.0): 多源 AFD 任务创建时从面板
  `/api/files/sha256` (v3.19.78) 拉预期指纹, 下载完自动比对 ✓/✗;
  旧面板/大文件未缓存 → 静默跳过 (同旧版)
- **卡死看门狗** (v0.16.0) — socket 连续 30s 零字节推进即判定连接僵死,
  立即拆段/换源重试 (旧版要挂满 15 分钟超时); 测网络层零字节而非速率,
  限速再慢也不误伤
- **失败自动重试** (v0.17.0) — 任务级失败按 1/5/15 分钟退避自动重启
  (最多 3 次), 服务器重启/网络抖动/宽带重拨分钟级故障自愈, 挂机不用守;
  手动「继续」清零计数; 超限停在失败态; 任务卡显示"N 分钟后自动重试"
- **计划限速** (v0.18.0) — 设置页按行配规则 (09:00-18:00 2, 支持跨午夜
  22:00-08:00 0 = 夜间不限), 引擎每 30s 按钟点自动切换令牌桶 (只在生效
- **任务级节点禁用** (v0.19.0) — 详情页每个供流节点带启用/禁用开关
  (即时生效): 知道某节点正忙时手动排除, 302 指过去立刻拒跟重连入口,
  入口源被禁则选源跳过 (宁可报错不硬吃); 禁用集合随清单持久化,
  重启恢复; 区别于吞吐自适应避让的自动降级, 这是显式人工排除
- **下载历史** (v0.20.0) — done 任务自动归档 (名称/大小/用时/平均速度/
  SHA-256 ✓✗/来源/完成时间), 侧栏「历史」页查看, 上限 500 条 FIFO,
  指纹后台算完自动回填; 单删/清空, 重启恢复
- **站点认证** (v0.20.0) — 新建任务高级区自定义请求头 (每行 Key: Value,
  Referer/UA/Cookie/Authorization …), 贯通探测与分段抓取, 显式头覆盖
  默认 UA —— 防盗链直链刚需
- **定时下载** (v0.20.0) — 新建任务可选定时开始 (datetime-local),
  scheduled 态显示「定时 MM-DD HH:MM」, 引擎巡回到点自动启动;
  手动「继续」= 立即开始; 过去时刻拒绝
- **批量导入升级** (v0.21.0, IDM 剪贴板批量下载) — 粘贴任意文本自动
  提取全部链接 (整段聊天记录/文档也行, 正则提取+中文标点边界),
  勾选列表逐条探测大小/类型 (并发 4 路陆续填上), 类型过滤 chips +
  全选/全不选, 只下载勾选项; 剪贴板多条自动进此列表
  值变化时换, 不产生突发); 配置后完全接管全局限速, 无命中 = 不限
- **一键全部恢复** (v0.21.2) — 工具栏「全部继续」: 恢复全部暂停/失败任务
  (ResumeAll 从 v0.10 就有, 一直没暴露到主界面 —— 14 个失败任务逐个点的教训)
- **调度面板** (v0.22.0, IDM Scheduler 同级入口) — 工具栏「调度」按钮
  (带定时任务数徽章) 一键直达: 定时任务列表 (立即开始/取消定时) +
  计划限速编辑 + 队列管理, 不再藏设置页与新建对话框
- **生产级八件** (v0.23.0): 失败系统通知 (挂机失败立刻知道) · 全局
  速度曲线 (下载页底部 canvas, 4 分钟窗口) · 重试次数可配 (设置页) ·
  **多队列** (每队列独立并发, 调度面板管理, 详情页移队列, main 满不堵
  其它队列) · 站点认证库 (按 host 记请求头一次, 新任务自动带) · 分类
  自动归档 (扩展名→压缩/视频/音乐/图片/文档/程序) · 代理设置 (重启生效) ·
  任务清单导入/导出
- **HLS/m3u8 下载** (v0.24.0) — .m3u8 链接自动识别: 多码率主列表选最高
  码率, 每段并发下载 + 按序拼接 (TS 直接可播), AES-128 加密流自动解密
  (key 缓存), 断点续传按已写前缀恢复; 不支持 live 直播流
- **FTP 下载** (v0.24.0) — 手搓 RFC 959 客户端 (textproto+PASV, 纯标准
  库): SIZE 探测 + REST 偏移断点分段下载, ftp://user:pass@host/path
- **自更新** (v0.24.0) — 设置页「检查更新」对比 gitea 最新 release;
  **下载即验签** (v0.37.2): 落地前校验 Authenticode 签名 (纯 Go 实现, 查映像
  摘要 + 签名与内容的绑定 + 签名者公钥), 签名者不是本机信任的发行者就拒绝
  替换 —— release 资产被换成别人的 exe 不会自我替换;
  **自动安装** (v0.37.3): 点「重启升级」客户端自动退出 → 独立替换器进程把
  新版换上去 → 自动重新拉起, 不用手动改名文件。替换前二次验签 (验不过就
  丢弃), 替换失败自动回滚 (旧版留一份 .old)
- **任务日志面板** (v0.25.0) — 详情页「日志」页签: 事件时间线 (开始/
  暂停/继续/分段重试耗尽/源停用), 环形 200 条, 排障不再两眼一抹黑
- **站点抓取** (v0.25.0, IDM Site Grabber 简版) — 批量导入新入口:
  填网页地址一键抓取页面全部链接 → 进勾选列表挑着下
- **ZIP 内容预览** (v0.25.0) — 完成的 zip 任务详情页一键列条目
  (名称/大小)
- **重启恢复修复** (v0.25.3) — manifest 登记的任务一律恢复, 不再因
  "无断点文件"蒸发 (批量导入未出字节的任务重启后全部消失的根因);
  无断点分段任务降级单流恢复, 点继续即下载
- **落盘打磨** (v0.17.0) — 断点状态 500ms 防抖合并写 (碎段场景不再每段
  全量 JSON+rename), 暂停/失败/完成/worker 收尾强制落盘兜底; 复用落盘
  文件句柄 (旧版每段开/关, Windows Defender hook 句柄关闭有感)
- **剪贴板监视 + 批量导入** (v0.10.0) — 后台检测复制的链接弹出添加提示
  (可设免确认自动添加); 「批量导入」每行一条链接各建一个任务
- **任务优先级** (v0.10.0) — 排队中的任务 ▲▼ 调序, 列表位置即队列顺序
- **完成后动作** (v0.10.0) — 全部任务结束且无暂停任务时: 无 / 退出客户端 /
  关机 (60 秒缓冲, `shutdown /a` 可取消)
- **下载前确认** (v0.12.0) — 新建任务先探测: 文件名 (可改)/大小/分段能力/
  磁盘剩余空间, 确认后再开始 (设置可关; 批量导入与剪贴板自动添加不受影响)
- **文件冲突策略** (v0.12.0) — 重名文件: 自动改名 (默认) / 覆盖 / 确认框里选;
  断点续传 (.afdstate) 不受影响
- **磁盘空间预检** (v0.12.0) — 开始前查目标盘剩余空间, 不足即拒并报差额
- **右键菜单 + 多选** (v0.12.0) — 任务行右键: 暂停/继续/打开目录/复制链接/
  复制 SHA-256/移除; Ctrl 多选、Shift 范围选批量操作
- **搜索与筛选** (v0.12.0) — 下载页搜索框 + 状态筛选 (全部/下载中/排队/
  已暂停/完成/失败)
- **退出下载警告** (v0.12.0) — 关闭/退出时有任务在下载, 询问框红字警告
- **任务栏进度条** (v0.12.0) — 下载中任务栏图标叠绿色进度 (ITaskbarList3),
  排队不定态, 空闲清除
- **主题与背景** (v0.11.0) — 默认暗色 / 白色亮色 / 纯黑 / 自定义 RGB 背景色;
  可设本地图片为应用壁纸。设置 → 外观。**壁纸自适应对比度** (v0.14.9):
  设壁纸时自动分析图片平均亮度 (canvas 像素采样, 全内嵌), 按亮度自适应
  调整面板不透明度 — 保证文字永远落在主题配色的可读区间 (亮图面板更实、
  暗图适度透出), 首次设图按亮度推荐暗化起点; 页头/工具栏/面包屑加玻璃底。
  **浮层实色** (v0.15.2): 对话框/右键菜单/toast/下拉选项一律实色底 ——
  悬浮组件压在壁纸任意明暗区域上, 半透明玻璃会让主题文字失去对比
  (浅色主题黑字悬在暗图区域直接看不见); 玻璃效果只属于应用内嵌面板
- **集群页** (v0.14.0) — 登录后侧栏出现「集群」: 服务器卡片 (头像/昵称/版本/状态,
  头像取自服务器 `/api/web-auth/avatar`)、集群统计 (在线节点/磁盘剩余/服务端版本/
  降级警告)、节点卡片 (在线/离线、磁盘用量条、延迟、负载、区域/模式);
  数据源 `/api/cluster/nodes`+`/api/cluster/status`, 集群页可见时 10s 轮询
- **UI 重设计** (v0.13.0) — 深色毛玻璃设计系统全量落地: 设计令牌体系 (8pt
  网格/三档圆角/三层阴影)、玻璃侧栏与标题栏、窄侧栏图标化 (hover 浮出提示)、
  全套内嵌 SVG 图标替换字符图标、任务卡/表格/对话框/右键菜单全部重绘,
  四主题 (暗/浅/纯黑/自定义) + 壁纸玻璃组合全覆盖
- **真实设置** — 下载目录 (原生目录对话框)、同时下载任务数、分段大小
- **会话分层** — 账号密码登录换取 7 天 `afd_session`; 401 自动判会话过期
- **收尾体验** — 下载完成弹系统通知, 详情页一键「打开所在目录」

## 使用

下载 → 启动 `afd-client.exe` (Windows)。

- **游客**: 「新建任务」粘贴直链 → 下载。
- **集群**: 设置 → 服务器 → 填面板地址/账号/密码 → 「连接」→ 侧栏出现「文件库」
  → 浏览目录 → 点「多源下载」。
- **关窗**: 点 × 首次弹询问 (放到托盘 / 关闭, 可记住选择); 缩到托盘后双击
  托盘图标唤回, 右键托盘可退出。

配置 `%USERPROFILE%\.afd-client.json` (权限 0600, 含会话 cookie —— 等同于已登录;
容忍记事本产生的 UTF-8 BOM):

```json
{
  "servers": [
    {"url": "https://afd.ll264a.xin", "user": "admin", "cookie": "afd_session=...", "token": "..."}
  ],
  "download_dir": "E:\\Download",
  "max_concurrent": 2,
  "chunk_mb": 8,
  "speed_limit_mbps": 0,
  "close_action": "",
  "clipboard_monitor": false,
  "clipboard_auto": false,
  "after_done": "",
  "skip_confirm": false,
  "conflict_policy": "",
  "theme": "default",
  "theme_rgb": "",
  "bg_image": "",
  "bg_dim": 45
}
```

`close_action`: `""` 每次询问 / `"tray"` 缩托盘 / `"exit"` 直接退出。
`skip_confirm`: true 时跳过下载前确认。`conflict_policy`: `""`(=auto-rename) / `overwrite` / `ask`。
`after_done`: `""` 无 / `"exit"` 退出客户端 / `"shutdown"` 关机。
`theme`: `default` 默认暗色 / `light` 白色 / `black` 纯黑 / `custom` 自定义
(配 `theme_rgb`: "R,G,B")。`bg_image`: 壁纸绝对路径 (客户端写入时会归一化为
正斜杠; 手写时 Windows 反斜杠路径的单 `\` 转义笔误会被自动修复)。

任务清单 `%USERPROFILE%\afd-client-tasks.json`: 记源地址 (不含凭证) 与断点位置,
恢复时按服务器地址重新挂会话凭证。

## 构建

```bash
# 需要 wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1)
wails build          # → build/bin/afd-client.exe
# 或纯 Go (无图标/清单):
go build -o afd-client.exe .
```

图标: `build/appicon.png` (1024²) 是唯一图标源; `build/windows/icon.ico` 若已存在
则**不会**被 wails 重新生成 (v0.9.0 之前一直嵌着 Wails 默认 W 的根因) —— 改了
appicon 后要么删掉 icon.ico 重建, 要么用 `go run ./build/icon-src/mkico` 重出。
托盘 ICO (`build/icon-src/tray_{color,gray}.ico`) 与生成脚本也在 icon-src/,
候选图标与预览页生成脚本同目录。

后端引擎纯 Go 标准库; 桌面层依赖 Wails 运行时 + fyne.io/systray (托盘)。

### Windows 安装包

```powershell
# 依赖 Inno Setup 6: winget install JRSoftware.InnoSetup
powershell -ExecutionPolicy Bypass -File build\installer\build-installer.ps1
# → build\installer\output\AFD-Client-Setup-v0.10.0.exe
```

- 每用户安装 (`%LOCALAPPDATA%\Programs\afd-client`), 无需管理员/UAC
- 桌面 + 开始菜单快捷方式 (桌面默认勾选), 可选开机自启 (默认不勾)
- 客户端正在运行 (托盘下载中) 时安装会提示先退出, **不会静默杀进程打断下载**
- 卸载只删程序本体; 配置 / 任务清单 / 已下载文件都在 `%USERPROFILE%`, 不动
- 静默安装: `AFD-Client-Setup-....exe /VERYSILENT /NORESTART`;
  静默卸载: `unins000.exe /VERYSILENT`
- 版本号单一来源是 `app.go` 的 `appVersion`, 构建脚本自动提取灌入安装包元数据

### 代码签名

安装包和 exe 都带 Authenticode 数字签名 (自签证书 `CN=AFD Client`)。

**装完提示「未知发布者」?** 这是自签证书的正常现象 —— 证书是我们自己签的,
Windows 不认识它。程序**完全正常使用**, 只是文件属性里的发布者显示为
「未知发布者」, SmartScreen 可能多问一句。

**想去掉这个提示?** 两个办法, 选一个:

| 办法 | 怎么做 | 适合谁 |
|---|---|---|
| **安装时勾选** | 安装向导的「附加任务」里勾「信任 AFD Client 的签名」, Windows 弹一次确认, 点「是」 | 大多数人 |
| **装完再信任** | 下载 `afd-client-signing.cer`, 双击 → 「安装证书」→ 「本地计算机」 | 已经装完了 |

> 信任只对**当前这台机器**生效, 别的电脑要各自信任一次。
> 撤销: `powershell -ExecutionPolicy Bypass -File build\signing\Trust-SigningCert.ps1 -Undo`

<details>
<summary>维护者: 出包与换证书</summary>

```powershell
# 自签证书, 一次性创建 (当前用户证书库, 私钥不可导出)
powershell -ExecutionPolicy Bypass -File build\signing\New-SigningCert.ps1
# 让这台机器信任这个签名 (Windows 会弹「安全警告」, 核对指纹后点「是」; -Undo 撤销)
powershell -ExecutionPolicy Bypass -File build\signing\Trust-SigningCert.ps1
```

- 签名工具 `signtool.exe` 不用装 SDK: 脚本从 nuget.org 取微软官方包里的那份,
  校验它自己的微软签名后放在 `build\signing\tools\` (已 gitignore)
- 公钥 `build\signing\afd-client-signing.cer` 入库, 不含私钥
- 自签构建出的安装包带可选任务「信任 AFD Client 的签名」(默认不勾, 静默安装
  也不选, 除非显式 `/TASKS=trustsign`): 勾选后每用户安装写入当前用户证书库
  (首次导入某张证书时 Windows 会弹「安全警告」核对指纹, 点「否」则不建立信任、
  不影响安装; 管理员「为所有用户」安装写入机器级, 不走这个确认框), 并在安装
  目录记账, 卸载时只撤销本次安装添加的那份信任 (Windows 可能再弹一次「根证书
  存储」删除确认; 若安装前本机已信任则原样保留, 卸载不动)
- 换商业 CA 证书 (零弹窗, 签名者显示真名) 见
  [docs/SIGNING-SWITCH.md](docs/SIGNING-SWITCH.md);
  采购比价见 [docs/CODE-SIGNING-PURCHASE.md](docs/CODE-SIGNING-PURCHASE.md)
  与 [docs/CODE-SIGNING-CN.md](docs/CODE-SIGNING-CN.md)

</details>

<details>
<summary>维护者: 自更新验签</summary>

- 自更新验签 (v0.37.2): `engine/authenticode.go` 纯标准库解析 PE 证书表 +
  PKCS#7, 校验映像摘要 (内容没被改)、messageDigest (签名与内容绑在一起)、
  签名者公钥 (签名确实是那张证书签的); 放行条件是"签名者是已知发行者"
  (编译进二进制的 `knownSigners` 白名单) 或"与当前客户端同一张证书"
- 换正式证书: 设环境变量 `AFD_SIGN_PFX=<pfx 路径>` (+ `AFD_SIGN_PFX_PASSWORD`)
  或 `AFD_SIGN_SHA1=<证书指纹>`, 流程不变; **非自签证书的构建不显示「信任证书」
  任务** (用户装机零弹窗)。换证书的完整步骤见
  [docs/SIGNING-SWITCH.md](docs/SIGNING-SWITCH.md)

## 测试

```bash
go test ./engine/            # 引擎单测 (登录契约 / 分段 / 续传 / 降级 / 调度 / 限速 / 优先级)
node frontend/guest_task_render_test.js   # 前端渲染契约
```

## 协议支持

| 协议 | 状态 |
|---|---|
| HTTP(S) 多源分段 (AFD 集群 + 任意直链) | ✅ |
| BT / 磁力 (内嵌引擎) | 规划中 |
| FTP / SFTP | 规划中 |

## Roadmap

- [x] 托盘常驻 (两态图标 / 完成通知 / 右键菜单 / 关窗询问) — v0.10.0
- [x] 校验和复核 (SHA-256 落盘后计算; 自动比对待服务端暴露文件指纹) — v0.10.0
- [ ] 内嵌 BT 引擎 (anacrolix/torrent), 磁力/BT 任务与 HTTP 统一队列
- [ ] 文件库搜索 (跨服务器按文件名/大小过滤)
- 完整的 IDM 功能对标与分期规划见 [docs/IDM_ROADMAP.md](docs/IDM_ROADMAP.md)
