# afd-client 项目交接说明 (v0.37.0, 2026-11-20)

> 给新会话的完整交接: 项目是什么 / 现在什么状态 / 改代码前必读的约束 /
> 测试防线怎么用 / 遗留清单。新会话开场把本文件喂给 AI 即可续上。

## 一、项目是什么

**AFD 客户端** (`E:\Work\DeepSeek\afd-client`): Wails v2.17.1 桌面下载管理器,
Go 引擎 (纯标准库) + 手写 JS 前端 (无框架, `frontend/dist/app.js` 单文件
~2900 行, go:embed 直嵌)。对标 IDM 的全功能下载器, 附带自建集群 (AFD 服务器
多源下载)。**用户日常以 IDM 的交互习惯为验收标准** — 所有语义争议以
"IDM 会怎么做"为裁决基准。

- 仓库: `E:\Work\DeepSeek\afd-client` (git, master 分支)
- 部署目标: `E:\Work\DeepSeek\afd\afd-client.exe` (客户端在跑会锁文件,
  先 Stop-Process 再覆盖, 再启动)
- 安装版: `C:\Users\ll264\AppData\Local\Programs\afd-client\` (要出安装包
  跑 `build\installer\build-installer.ps1`)
- 相关仓库: `E:\Work\DeepSeek\afd` (服务端, 不常动)

## 二、当前状态 (v0.36.1)

- 运行中: 客户端含 v0.26→v0.36.0 全部修复
- **四轮全盘扫描 + 一轮真机 GUI 扫描共修复 95+ 项 bug**, 全部清单在
  `docs/IDM_ROADMAP.md` 二·二十二 ~ 二·三十二 节
- **v0.35.5 第五轮全盘扫描** (三路子代理 + 逐条核实): rebuildHLS 失败
  僵尸+槽位泄漏 / 登录后凭证回挂 refreshAfdCreds / maybeAfterDone 补
  probing+scheduled+待重试 / FTP 挂限速桶 (rateWriter) / pauseSeq 窗口
  暂停守卫 / streamSource CL 短收封口 / 持久化诚实化 (重试+导入计数+
  登录解析) / States 锁序解嵌套 / 前端右键卡片删除假成功对齐批量 /
  pollTasks 挂起保护 / m3u8 徽标 / session 事件收敛。回归
  `engine/v355_test.go` 9 条, 清单见 roadmap 二·三十七
- **v0.34.0 逻辑审计** (三路子代理, 2×P1+8×P2+13×P3): HLS 跨重启恢复
  (此前半成品续传会被 m3u8 文本覆写) / HLS 写盘失败 worker 无限重下挂死 /
  queued 僵尸 / Pause 复活 / qActive 错位 / writeErr 虚账 / 200 漂移守卫 /
  前端创建入口双击互斥 / JS extractURLs 与引擎对齐 / dt-queue 事件委托等,
  全部清单见 roadmap 二·三十
- **v0.34.1 剪贴板弹框三重去重** (用户实机撞上"点了下载对话框又弹回来")
- **v0.35.0 收尾批**: FTP 流式化 (流式不变量覆盖全部协议) / States 减负
  (日志+段表拆 TaskDetail 按需拉) / Esc 显式对话框栈 / 206 缺 Content-Range
  严守 / versionLess dev / 导入 OutDir 钳制 / 设置页绑定解耦
- **v0.35.1 真机 GUI 驱动扫描** (Computer Use 跑真实客户端):
  探测定型后不落状态→崩溃恢复降级单流重下整个文件 (已修) / 清单不记未完成
  任务 size→状态文件缺失时恢复降级 (已修) / 本地文件行内删除无确认框
  (v0.34.0 半修, 已补全)
- **真机 GUI 测试已做** (Computer Use): 剪贴板旅程/暂停续传/批量/删除
  全链路逐字节校验通过 (测试床脚本在 E:\Work\DeepSeek\tools\gui-test\)
- 测试防线三层 (全部绿): 契约测试 (`node frontend/guest_task_render_test.js`)
  → 引擎全量 (`go test ./engine/`, ~110-140s) → E2E 十一步旅程 + 盲区 5 条
  + v320/v330/v334/v350 回归组
- 竞态检测器 (`go test ./engine/ -race`) 全量 exit 0
  (**本机无 C 编译器, race 需便携工具链**: gcc 在
  `E:\Work\DeepSeek\tools\w64devkit\w64devkit\bin`, 跑 race 前把该目录
  加进 PATH + `CGO_ENABLED=1`)

## 三、改代码前必读 (踩过的坑就是这些)

### 构建与验证

```
go build ./...                                  # 编译
go vet ./engine/                                # 静态检查
go test ./engine/ -count=1 -timeout 300s        # 引擎全量 (~110-130s)
node frontend/guest_task_render_test.js         # 前端契约测试
wails build                                     # 出包 (必须 wails build!)
```

- **交付 exe 一律 `wails build`** (本机 `C:\Users\ll264\go\bin\wails.exe`,
  产物 `build/bin/afd-client.exe`)。`go build` 直编的 exe 没有 .rsrc 资源
  段 —— 启动正常但任务栏显示通用白框图标 (v0.29.0 交付踩过)。
- 部署后 `ExtractAssociatedIcon` 验证图标 + 启动截图确认。

### 架构不变量 (违反 = 死锁/竞态, 三轮审计血泪)

1. **锁序 m.mu → t.mu 单向**。禁止持有 t.mu 调任何拿 m.mu 的 Manager 方法
   (PinEntry/SpeedScheduleNow/saveManifest/recordHistory/pump/releaseSlot/
   requestStart 等)。`status()` 拿 t.mu —— **持 t.mu 时禁止调 status()**
   (不可重入, v0.30.0/v0.30.1 两次踩)。v0.30.1 的 PinEntry "修复"只加了
   注释没动代码, v0.30.3 复查才真修 —— **每项修复提交前必须 grep 验证落地**。
2. **conf 字段写在 m.mu 下, save() 序列化在 c.mu 下** (v0.31.0 挪进锁内)。
   新 setter 模式: `m.mu.Lock(); m.conf.X = v; m.mu.Unlock(); return m.conf.save()`。
3. **任务生命周期语义** (E2E 旅程测试钉死, 改前读 `engine/e2e_journey_test.go`):
   - 添加 ≠ 下载: 剪贴板检测 → 弹「添加下载任务」框, 点开始才创建
     (静默自动下载模式 v0.29.0 已废除, 不许复活 — 流量红线)
   - 同链接同时只允许一个进行中任务 (down/queued/probing/scheduled 算
     进行中, error/paused/done 放行重新添加)
   - 删除 = 用户勾选决定删不删文件 (`RemoveEx(id, deleteFile)`,
     确认框带「同时删除磁盘上的文件」勾选, 默认勾上)
   - done 任务跨重启保留在列表 (manifestDoneKeep=50 FIFO), done 恢复
     不重下 (restoredDone 标志 + status() 早期返回)
   - 暂停 = 立即断流 (Pause 取消全部在途 fetch, fetchCancels 注册表)
   - createTask 撞号递增 (定号在 newTask 之前); Remove 清 pending
4. **createTask 有 createMu 串行化** (查重/冲突改名/注册的原子性) —
   并发批量导入同名镜像会交错写坏同一文件。
5. **每项修复必须有回归测试** (P0/P1 必须有), 修完跑三层。
6. **wailsjs 生成文件**: `wails build` 会重新生成 `frontend/dist/wailsjs/`,
   有 diff 就一并提交。
7. **前端契约测试断言的是 id/子串**: 改 markup 时保住被断言的 id
   (batch-list/batch-picked/batch-cols/dl-selall/dl-delbatch/set-* 等),
   断言挂了先看是不是 id 改名。

### 大文件下载性能 (v0.29.1 实测数据)

- 段大小自适应: ≥64MB 文件 eff = max(用户配置, min(16MB, size/连接数))
- 实测: 2MB 段 1.4 MB/s / 16MB 段 18.7 MB/s (每次 Range 请求服务端有
  1~3s 固定开销, 段越小开销占比越高)
- **已知余量**: 16MB 段 fetchRange 整段缓冲 (8×16=128MB 内存); 要再快
  需要"边拉边写"流式改造 (段可放大到 64MB+, 开销占比趋零) — 未做
- 本地回环 httptest 会把响应一次性写进内核缓冲: **暂停断流断言必须用
  服务端限速慢服务器** (slowRangeServer), 回环下"取消后已发出数据照样读完"

## 四、测试防线

| 层 | 命令 | 覆盖 |
|---|---|---|
| 契约 | `node frontend/guest_task_render_test.js` | 前端 markup/绑定/语义子串 (~100 条断言) |
| 引擎全量 | `go test ./engine/ -count=1 -timeout 300s` | 单元 + 回归 (~110-130s) |
| E2E 旅程 | `go test ./engine/ -run TestE2E_UserJourney` | 十一步用户旅程 (复制→添加→暂停→重启→恢复→完成→删除→重加→失败) |
| 竞态 | `go test ./engine/ -race -timeout 1200s` | 检测器全量 (慢 3-5 倍, 按需) |

- E2E 旅程十一步: ①复制提取 ②添加入列 ③下载中 ④暂停即断流
  ⑤重启→恢复续传 ⑥完成在列表+文件在盘 ⑦再重启保留 ⑧删除+文件
  ⑨同链接重加 ⑩失败可重加 (每步对应一个曾经炸掉的 bug, 扩展前读文件头注释)
- 回归测试分组: v260/v304_test.go 按版本号前缀
- **新增修复必须补回归断言** — 本会话 62+ 项修复每个都有对应断言

## 五、遗留清单 (v0.35.0 清偿后剩余)

### 已清偿 (v0.32.0 → v0.35.0, 详情见 IDM_ROADMAP 二·二十九~三十一)

流式改造 (#1/#12, 含 v0.35.0 的 FTP 最后一截) / ServerCards 并发 (#4) /
speed_schedule 边缘 (#9) / 方括号 URL (#10) / 死代码 (#11) / 批量截断提示
(#6) / dt-queue 交互守卫 (#8) / E2E 盲区 5 条 / States 减负 (#5) / Esc
对话框栈 (#7) / 206 严守 / versionLess dev / 导入 OutDir 钳制 / 设置页绑定
解耦 / 剪贴板弹框三重去重 (v0.34.1) / 逻辑审计 2×P1+8×P2 (v0.34.0);
FTP 数据连接 deadline (#2) 确认 v0.25.4 已修, 注销。

### 仍开放 (全部需外部条件或有意为之)

1. update 无签名校验 (需服务端发布流程配 SHA256)。
2. FTP 全程明文 + 凭据随清单落盘 (协议固有, ftp.go 头部已备案; 仅内网)。
3. HLS 直播流显式拒绝 (有意为之, hls.go 已备案)。

### 想法 (用户未确认)

- 通配符批量生成 (IDM 地址页: file(*).zip + 1~100 → 100 条链接) — 用户
  之前选过"暂不加"
- BT/磁力 (UI 已有占位徽章; 服务端有 anacrolix 参考实现)
- 浏览器接管 / 站点抓取增强 (roadmap P3)

## 六、关键文件地图

| 文件 | 内容 |
|---|---|
| engine/task.go | 任务核心: worker/runChunk/pause-cancel/HLS worker+writer/重试 |
| engine/engine.go | Manager: createTask(串行化+撞号)/manifest(done 持久化)/States/finisher |
| engine/http.go | 网络层: Transport(fetchRange/限速/看门狗/Content-Range 守卫) |
| engine/library.go | 文件库聚合/RenameLocalFile/sanitizeFileName(Windows 加固) |
| engine/config.go | 配置持久化 (save 全程持 c.mu) |
| engine/e2e_journey_test.go | 端到端旅程 (改生命周期语义前必读) |
| engine/v260_test.go / v304_test.go | 近期修复的回归组 |
| frontend/dist/app.js | 前端全部逻辑 (单文件, 改前跑契约测试) |
| frontend/dist/index.html | markup (id 被契约测试断言) |
| docs/IDM_ROADMAP.md | 全部版本的历史与语义决策 |
| build/installer/build-installer.ps1 | 安装包出包流程 |

## 七、与用户协作的注意事项

- 用户以 IDM 为验收标准, 报 bug 时先问自己"IDM 这个场景怎么做的"
- 破坏性操作 (删除/清空) 一律确认框 + 用户勾选决定删不删文件
- 语义争议先查 E2E 旅程测试有没有钉过, 没钉就补一条再修
- 修完 bug 立即补回归断言 (62+ 项修复每个都有), 同坑不摔第二次
- 提交前逐项 grep 验证"声称已修"的都真的在代码里 (v0.30.1 有 3 项假修教训)
- 用户会全屏/用流量/多任务并发 — 任何语义假设都要在这些场景下成立

## 八、v0.36.0 十倍打磨批次 (2026-11-18)

引擎: saveManifest 防抖 (定型/删除保持同步!) / HLS 凭证贯穿 / HLS 段级
重试 + 暂停不误标 error / 限速 SetRate 热更 / 磁盘余量预检 (256MB 线)。
前端: 列表 keyed 差分渲染 (stub 已支持移动语义) / 排序 + 计数徽章 /
重试失败+清除已完成 / 窗口记忆 / Del+Space 快捷键 / 删除与认领逻辑收敛。
回归 `engine/v360_test.go` 6 条, 清单见 roadmap 二·三十八。

## 九、v0.36.1 服务器身份展示 (2026-11-18)

ServerCards 30s 缓存 + ServerCardsRefresh 绑定 (Login/Disconnect/Logout
失效); 前端 srvProfiles 缓存层 + srvAvatarHTML/srvChipHTML; 文件库服务器
行 chip 化 ("N 源"→身份 chip), 设置页服务器行头像化 (昵称+探测状态)。
集群页渲染未动 (手动刷新按钮改走 Refresh)。回归 TestV360_ServerCardsCache。

**注意 (wails 2.17.1 实测)**: `wails build` / `generate module` 对**新增的
Go 绑定方法不重新生成** `wailsjs/go/main/App.js|d.ts` (runtime/* 会重生成;
v0.36.1 的 ServerCardsRefresh 是手工补的 shim —— 运行时按方法名动态解析,
Go 方法在二进制里即生效; 未来 wails 升级若恢复生成会幂等一致)。

## 十、v0.36.2 Windows 兼容性 + 打包 (2026-11-20)

sanitizeFileName 补保留设备名/结尾点空格/DEL (回归
TestV360_SanitizeWindowsNames); 安装包补 WebView2 检测+内置官方引导器
(~1.9MB 随包) + 安装模式可选 (每用户/全用户); 出包脚本加便携 zip;
沙盒化安装/卸载 e2e 通过。打包命令:
`powershell -File build/installer/build-installer.ps1` (wails build →
ISCC → 安装包 + 便携 zip)。注意 PS5.1 读中文 ps1 必须 UTF-8 带 BOM。

## 十一、v0.36.3 命令行接口 (2026-11-20)

`afd-client.exe /d <url> [/p <目录>] [/f <名>] [/a|/n]` —— IDM 同款。
次实例经单实例回环端口转发 `add\t<JSON>` → 首实例 emit cli:add →
前端 handleCliRequest (静默直建/非静默预填)。解析/协议回归 cli_test.go
(package main)。无新增绑定方法。浏览器接管的基座 (下一步: afd:// 协议
处理器 + 浏览器扩展)。

## 十二、v0.37.0 对照 IDM 的批量补齐 (2026-11-20)

afd:// 协议处理器 (运行时/安装包/手动 .reg 三处注册; 永远非静默——网页
可触发, 静默=drive-by) + 浏览器扩展 (browser-extension/, MV3, selfcheck
36 项) + 队列级周期调度 (config.queue_schedules, 跨午夜, 调度面板 UI) +
BT/磁力 (anacrolix/torrent, 单文件种子, 懒创建不空跑 DHT, -tags nobt
降级构建)。

注意:
- exe 12.8MB → 26MB (anacrolix 依赖; BT 是唯一非标准库模块)。
- race 回归用 `go test ./engine/ -race -tags nobt` (本机 w64devkit 的
  bigobj COFF 与 cgo 不兼容, 与服务端同一约束)。
- 验证脚本坑: node 的 '/tmp' = C:\tmp, Git Bash 的 /tmp = 用户 Temp ——
  写/读日志必须同侧 (本次一度误判"协议没通")。
