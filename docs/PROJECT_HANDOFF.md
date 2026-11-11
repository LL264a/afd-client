# afd-client 项目交接说明 (v0.33.1, 2026-11-12)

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

## 二、当前状态 (v0.33.1)

- 运行中: 客户端含 v0.26→v0.33.1 全部修复
- **三轮全盘扫描共修复 62+ 项 bug**, 全部清单在 `docs/IDM_ROADMAP.md`
  二·二十二 ~ 二·二十九 节
- **v0.32.0 流式改造**: fetchRange 边拉边写 (io.Writer 逐块), 部分进度
  保留 (中断/暂停不再丢已拉字节), 内存峰值 128MB→8MB, 大文件自适应段
  上限 16MB→64MB
- **v0.33.0/1 清尾**: ServerCards 并发化 / speed_schedule 边缘 / IPv6
  URL / dt-queue 交互守卫 / RenameLocalFile 死锁修复 (盲区测试抓出) /
  markUnauthorized 去重 / 节奏注入变量原子化 (race 全量从"时序性炸"回到
  exit 0) / E2E 盲区 5 条旅程
- 测试防线三层 (全部绿): 契约测试 (`node frontend/guest_task_render_test.js`)
  → 引擎全量 (`go test ./engine/`, ~110-140s) → E2E 十一步旅程 + 盲区 5 条
  (`engine/e2e_journey_test.go` + `engine/e2e_blindspots_test.go`)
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

## 五、遗留清单 (v0.33.1 清偿后剩余)

### 已清偿 (v0.32.0→v0.33.1, 详情见 IDM_ROADMAP 二·二十九)

流式改造 (#1/#12) / ServerCards 并发 (#4) / speed_schedule 边缘 (#9) /
方括号 URL (#10) / srcSpeedOf 死代码 (#11) / 批量截断提示 (#6) /
dt-queue 交互守卫 (#8 局部) / E2E 盲区 5 条全部落地;
FTP 数据连接 deadline (#2) 确认 v0.25.4 已修, 注销。

### 仍开放 (按价值排序)

1. **FTP 抓取流式化** — fetchRange 的 FTP 分支仍整段缓冲 (v0.32.0 的
   同根尾巴); HTTP 主路径已流式。
2. States() 每 600ms 全量深拷贝 (含 ≤200 行日志; 应按需拉取)。
3. Esc 覆盖了全部对话框但 z-index 叠层顺序仍是 DOM 序 (del-dlg 恒在
   confirm-dlg 之上; 应维护显式对话框栈 — dt-queue 只做了聚焦守卫)。
4. update 无签名校验 (有 Content-Length 比对; 进阶: release 附 SHA256,
   需服务端发布流程配合)。
5. FTP 全程明文 + 凭据随清单落盘 (协议固有, v0.33.0 已在 ftp.go 头部
   备案: stripCredentials 只剥 afd cookie/token, FTP 凭据在 URL 内,
   剥掉则无法续传重登; 仅建议内网使用)。
6. **FTP/SFTP/BT/磁力 = 规划中未实现** (v0.33.2 备案): UI 设置页有
   "规划中"徽标, 新建框输入即提示"暂不支持"并拒提交; FTP 客户端引擎
   已有 (v0.24.0, Source kind="ftp") 但前端无入口。
7. **HLS 直播流显式拒绝** (v0.33.2 备案): hls.go 对无 #EXT-X-ENDLIST 的
   live 播放列表报错拒绝 (下载只会得到截断片段) — 有意行为, 非缺口。

### v0.33.2 全盘功能完整性扫描结论 (双路子代理 + 引擎/前端对账)

- 引擎: 无 TODO/FIXME 桩; config 17 字段全部有消费点; wailsjs 绑定与
  app.go 完全一致, 前端调用零断链。
- 前端: 无死按钮 (委托式 listener 台账对账), 无死函数; 清掉 1 个永不
  显示的 hdr-dispatch 徽章 + 4 个死 SVG 符号 + 1 个孤儿 data-status。
- 修复 2 个真缺口: ①批量/多行路径 m3u8 不路由 HLS 引擎 (当普通文件
  下载) → StartURLAs 补路由 + 回归; ②导入任务时损坏 manifest 被静默
  清空 → 报错取消 + 回归。
- 死绑定面 (前端零调用但保留, 属迭代残留非缺口): App.StartHLS/
  StartURL/StartURLAs/StartTask/ListFiles/Logout/ProxyURL/ConflictPolicy
  getter, Client.PanelGet。

### 想法 (用户未确认)

- 通配符批量生成 (IDM 地址页: file(*).zip + 1~100 → 100 条链接) — 用户
  之前选过"暂不加"
- BT/磁力 (UI 已有占位徽章)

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
