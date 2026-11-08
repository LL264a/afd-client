# 文件库 IDM 化改造计划 (v0.26.0)

> 本文档是**独立会话的开工说明书**: 背景现状 / 需求验收标准 / 逐项 TODO /
> 技术方案 / 测试与交付。按顺序执行, 每项完成打勾。
> 仓库: `E:\Work\DeepSeek\afd-client` (Wails 桌面应用, Go 引擎 + 纯 JS 前端)

---

## 0. 开工前必读 (现状与约束)

### 0.1 代码定位 (全部已核实, 不要重新摸索)

| 模块 | 位置 | 现状 |
|---|---|---|
| 文件库数据聚合 | `engine/library.go` — `FileLibrary()` / `mergeLocalOnly()` / `annotateLocalState()` | 本地文件来自 `os.ReadDir(下载目录/子目录)`, **不过滤 `.afdstate.json`** (用户截图已出现断点状态文件混入) |
| 文件库渲染 | `frontend/dist/app.js` — `renderLibrary()` (≈L145-234) | 服务器层表 `#lib-body`, 本地层表 `#lib-local-body`; 行 = `<tr>`; 每行勾选框 `.srv-chk`/`.loc-chk`; 勾选集 `srvSel`/`locSel` (Set, 键 = path / local_path) |
| 行内按钮 | 同上 L188/228 | 本地行 = 「打开文件」+「删除」; 服务器行 = 状态按钮 + 「删除」 |
| 右键菜单组件 | `frontend/dist/app.js` — `showCtxMenu()` / `buildCtxMenu()` / `#ctx-menu` | 已有现成组件 (任务列表在用), 直接复用 |
| 打开文件/目录 | `app.go` — `OpenPath(path)` / `OpenDir(dir)` | 已存在, 前端直接调 |
| 删除本地文件 | `engine.DeleteLocalFile(full)` | 已存在, 会连带删 `.afdstate.json`, 且校验路径在下载目录内 |
| 下载历史 | `engine.History()` → `[]HistoryEntry{Path, FinishedAt, SourceURLs, ...}` | 文件按 Path 可查到完成时间 (T2 默认排序的数据源) |
| 设置 | `engine/config.go` Config / `SettingsView` (engine.go) / 设置页 `frontend/dist/index.html` `#set-*` | 加设置项的现成模式: Config 字段 + SettingsView 字段 + Set 方法 + `renderSettings` 回显 + change 绑定 |
| 内部状态文件 | `engine/task.go` `stateSuffix = ".afdstate.json"` | 所有需要"隐藏内部文件"的过滤都用这个后缀 |

### 0.2 硬约束

- **前端是手写单文件** `frontend/dist/app.js` (无构建步骤, go:embed 直嵌), 改完即生效, 保持原风格 (innerHTML 模板 + `data-*` 事件委托), 不引框架/不引 npm。
- **引擎保持纯标准库**。
- 全部 UI 文案中文, 与现有 `STATUS_LABEL`/toast 风格一致。
- **仓库当前有未提交的 v0.25.4 / v0.25.5 改动** (下载核心修复 + 任务先行)。开工第一件事: 先跑 `go test ./engine/` 确认绿, 然后按 §5 的提交顺序先提交这批旧改动, 再开始本计划的提交。
- 构建/验证命令:
  - `go build ./...`、`go vet ./engine/`、`go test ./engine/ -count=1`、`node frontend/guest_task_render_test.js`
  - 出 exe: **一律 `wails build`** (本机: `C:\Users\ll264\go\bin\wails.exe`,
    产物 `build/bin/afd-client.exe`)。
    - ⚠ **不要用 `go build` 直编出交付 exe**: wails 的图标/清单/版本信息是
      `wails build` 时临时生成 .syso 链接进来的 (链接完即删, 仓库里没有)。
      `go build` 直编的 exe **没有 .rsrc 资源段** —— 启动、功能全正常,
      但任务栏显示通用白框图标, 右键属性也没有版本信息 (v0.26.0 交付时
      踩过: `go build -tags "desktop,production" ...` 编译不报错, 看起来
      能用, 任务栏图标却是丢的)。
    - `go build` 只用于跑测试/临时验证, 不出交付物。
  - 部署: 覆盖 `E:\Work\DeepSeek\afd\afd-client.exe` (客户端在跑会锁文件, 关掉再覆盖)

---

## 1. 需求 → 验收标准 (用户原话的精确化)

| # | 用户需求 | 验收标准 |
|---|---|---|
| R1 | 完成后的文件加「打开文件夹」 | 本地文件行 (及详情/右键) 能直接打开文件所在目录 |
| R2 | 文件库 IDM 式表格对齐 | 名称/大小/修改时间列对齐 (等宽数字、省略号、表头吸顶), 行内按钮收敛 |
| R3 | 点表头排序 | 点「名字」按 A→Z; 可按大小/时间; **默认 = 下载完成顺序**, 只有点击表头才触发排序; 再点切升降; 第三下回到默认顺序 |
| R4 | 右键菜单 (IDM 同款) | 右键本地文件: 打开 / 打开方式… / 打开文件夹 / 重命名 / 重新下载 / 删除 / 属性; 右键服务器文件: 多源下载 / 打开 / 删除 |
| R5 | 行内按钮可显隐 | 设置项控制「打开文件/打开文件夹」按钮显示或不显示 (右键/双击兜底), 表格更简洁 |
| R6 | 滑动框选 | 在表格上按住左键拖动 (含从下往上) 画半透明选框, 划过即选中, 松手定格; Ctrl 追加 / Shift 范围 / Ctrl+A 全选 |
| R7 | (截图暴露) `.afdstate.json` 混进本地文件列表 | 本地文件库不再出现任何内部状态文件 |

---

## 2. TODO 清单 (按此顺序做, 每项独立提交)

### T1 隐藏内部状态文件 `[引擎, 0.5h]`
- [x] `engine/library.go` `mergeLocalOnly()`: `if strings.HasSuffix(de.Name(), stateSuffix) { continue }`
- [x] `annotateLocalState()` 同样跳过 (防服务器列表里同名)
- [x] 引擎测试: 下载目录里放 `x.bin` + `x.bin.afdstate.json`, 断言 `FileLibrary()` 的 `LocalEntries` 只含 `x.bin` (仿 `v141_test.go` 的写法)
- **验收**: 用户截图场景不再出现 `.afdstate.json` 行

### T2 本地行加「打开文件夹」+ 表格对齐 `[前端, 1h]`
- [x] 本地行按钮区加 `data-lib-opendir="目录路径"` 按钮 (调 `App.OpenDir`), 现有 `#dl-list` 的事件委托处 (L1763 附近有同款) 加分支
- [x] 表格对齐: `index.html`/样式补 `.lib-table` 规则 —— 名称列左对齐可省略、大小/时间列 `font-variant-numeric: tabular-nums` 右对齐、表头 `position:sticky`、行高一致
- **验收**: 截图布局中「打开文件夹」「打开文件」并存且对齐

### T3 表头排序 (默认 = 完成顺序, 点击才排) `[前端, 2h]`
- [x] 排序状态: `libSort = { key: null, dir: 1 }` (`key ∈ null|"name"|"size"|"time"`; null = 默认顺序)
- [x] 表头渲染成可点: 名字 / 大小 / 修改时间, 当前排序列带 ▲/▼
- [x] 点击循环: 无 → 升 → 降 → 无 (回到默认)
- [x] **默认顺序定义 (重要)**:
  - 本地层: 按完成时间 — 启动时调一次 `App.History()` 建 `Map<path, FinishedAt>` 缓存 (T5 重新下载后失效可重建); 历史里没有的文件 (外部放入) 排在已完成之后, 按名称升序
  - 服务器层: 保持服务器返回顺序 (不动)
- [x] 大小排序对目录/未知大小 (size=0) 固定排尾; 时间排序对空时间串排尾
- [x] 排序是纯前端内存操作, 不改引擎
- **验收**: 默认进入 = 完成顺序; 点名字 ABCD; 点大小/时间生效; 第三下回到默认

### T4 右键菜单 (IDM 同款) `[前端 + 少量引擎, 3h]`
- [x] 复用 `showCtxMenu()`: 本地行右键 → 菜单项:
  - 打开 (`App.OpenPath`)
  - 打开方式… (见 §3.3 方案, 先验证后落地)
  - 打开文件夹 (`App.OpenDir(dir)`)
  - 重命名 (T6 引擎新函数; 就地行内编辑或小输入框)
  - 重新下载 (见 §3.4)
  - 删除 (`App.DeleteLocalFile`, 已有确认)
  - 属性 (小弹窗: 名称/大小/修改时间/完整路径/SHA-256 如果历史里有)
  - 多选时: 打开文件夹 / 删除 / 属性 作用于所选集合
- [x] 服务器行右键 → 多源下载 / 打开(目录已下载时) / 删除
- [x] 右键先选中该行 (Windows 语义), 再弹菜单
- [x] `RenameLocalFile(oldPath, newName string) error` (engine/library.go):
  - 校验: 目标在下载目录内 (仿 `DeleteLocalFile` 的 Rel 校验), 非法字符过滤 (复用 `sanitizeFileName`), 同名已存在报错
  - `os.Rename` 文件 + 同步 rename `.afdstate.json` (有则一起)
  - 引擎测试: 改名后状态文件跟着走; 越界路径拒绝
- **验收**: 截图 2 的菜单逐项可用 (「打开方式」除外, 见 §3.3)

### T5 「重新下载」数据通路 `[前端, 1h]`
- [x] 右键「重新下载」: `Map<path, HistoryEntry>` 里查该文件 → 有 `source_urls` → `App.StartURLBatch(urls, dir, 8)` (v0.25.5 任务先行, 立即入列)
- [x] 历史没有的本地文件 → 菜单项置灰 + title 说明
- [x] 服务器层「重新下载」= `App.BuildMultiSourceTask(relPath, ...)`
- **验收**: 已完成文件右键重下 → 列表立即出现新任务 (改名规则避免冲突)

### T6 行内按钮显隐设置 + 双击行为 `[引擎配置 + 前端, 2h]`
- [x] Config 新字段:
  ```go
  LibInlineButtons string `json:"lib_inline_buttons,omitempty"` // ""(=all) | "none" 行内只留勾选
  DblClickAction   string `json:"dblclick_action,omitempty"`   // ""(=open) | "folder" | "none"
  ```
- [x] `SettingsView` + `SetLibInlineButtons()` / `SetDblClickAction()` + 设置页两个下拉 (`#set-libbtn` / `#set-dblclick`) + `renderSettings` 回显
- [x] `renderLibrary()` 按设置渲染行内按钮: `all` = 打开文件 + 打开文件夹 + 删除; `none` = 只留勾选框 (操作全走右键/双击)
- [x] 行 `dblclick` 事件 → 按设置打开文件 / 打开文件夹 / 无; 单击勾选互不干扰 (区分 click/dblclick 用 250ms 定时器或只绑 dblclick 在行非按钮区)
- **验收**: 设置隐藏后行内只有勾选框; 双击按配置动作; 右键功能完整兜底

### T7 滑动框选 (rubber-band selection) `[前端, 3h]`
- [x] 方案见 §3.1。实现为一个可复用函数 `attachRubberBand(container, rowSelector, isSelected, setSelected)`
- [x] 行为:
  - 在表格容器空白处按下左键 (目标不是按钮/勾选框/链接) → 起点
  - `pointermove` (setPointerCapture) 画绝对定位选框 div (半透明 brand 色, `pointer-events:none`)
  - 每帧对可见行 `getBoundingClientRect()` 与选框求交 → 相交行进入选择集
  - 支持任意方向 (含从下往上滑); 容器滚动时按最新几何重算
  - `pointerup` 结束, 移动 <3px 视为普通点击不触发
  - Ctrl = 追加选择 (起点时快照基线), Shift = 锚点范围, 无修饰 = 清空后从零选
  - `Ctrl+A` 全选当前层 (keydown 监听, 输入框聚焦时跳过)
- [x] 本地层与服务器层各挂一个 (选择集仍是 `locSel`/`srvSel`, 与现有勾选框双向同步)
- **验收**: 按住从最后一条往上滑 → 划过全部选中; 「删除所选 (N)」计数正确
- **注意**: 这是标准 Windows「橡皮筋/框选」交互 (Explorer 列表原生行为), Web 无原生 API, 必须自绘, 不要找现成依赖

### T8 收尾 `[0.5h]`
- [x] `guest_task_render_test.js` 补渲染用例: 排序默认/点击、行内按钮 none 模式、右键菜单项存在
- [x] `go test ./engine/` 全绿 + `node frontend/guest_task_render_test.js` 通过
- [x] 版本号 `app.go appVersion → v0.26.0`; `docs/IDM_ROADMAP.md` 补一节
- [x] 出 exe + 部署 (§0.2 命令), 手工过一遍 §4 验收清单

---

## 3. 技术方案备注

### 3.1 滑动框选 = Windows「橡皮筋选择」(rubber-band / marquee selection)
Windows 资源管理器/列表控件的原生特性: 在列表空白处按下并拖动, 出现一个
半透明虚线矩形, 与矩形相交的条目被选中, 方向任意。Web 里没有原生 API,
标准实现三件套:
1. `pointerdown` 记起点 (排除按钮/复选框命中), `setPointerCapture`
2. `pointermove` 更新一个 `position:absolute; pointer-events:none` 的选框
   div (left/top/width/height 用起点与当前点归一化后的 min/abs)
3. 每次移动对候选行做 `getBoundingClientRect()` 与选框 `rect` 求交
   (`a.left < b.right && a.right > b.left && a.top < b.bottom && a.bottom > b.top`),
   交叠 = 选中。滚动容器时选择逻辑基于视口坐标自动正确。
陷阱: 与行 click/dblclick 冲突 (3px 阈值判定拖动); 与已有勾选框联动 (框选
结果写回 `locSel`/`srvSel` 后 `renderLibrary()` 重绘)。

### 3.2 排序三态循环
`点击: null → asc → desc → null`。默认 (null) 永远 = 完成顺序, 满足
"别搞混了" 的要求 —— 排序只在表头点击后生效, 新完成的文件在默认顺序下
追加到对应位置。

### 3.3 「打开方式…」(Windows OpenWith 对话框)
无公开 Go API, 用 shell 调用: `rundll32.exe shell32.dll,OpenAs_RunDLL <path>`。
在 Win10/11 实测; 若无效改用 `explorer.exe` 方案或菜单项去掉 (不阻塞交付)。
`exec.Command("rundll32.exe", "shell32.dll,OpenAs_RunDLL", path)`。

### 3.4 「重新下载」的文件名冲突
重下任务与已存在文件同名 → v0.25.5 起 auto-rename 策略自动落 `x (1).ext`,
无需额外处理; 菜单里不用做特殊逻辑。

---

## 4. 交付前手工验收清单

> 2026-11-09 实机验收完毕 (headless Edge + CDP 驱动真实前端 42 项断言全过;
> 引擎侧用真实下载目录 E:\Download\Afd 跑过; 另加真实 exe 启动截图)。

- [x] 本地列表无任何 `.afdstate.json` (真实目录 20 个文件 + 6 个状态文件 → 列表 20 条, 状态文件 0 泄露)
- [x] 默认顺序 = 完成顺序; 点表头三类排序 + 三态循环 + ▲▼ 指示
- [x] 「打开文件」「打开文件夹」都工作; 设置隐藏行内按钮后右键/双击兜底完整
- [x] 右键菜单: 打开 / 打开方式 (本机 Win11 实测弹出系统「选取应用」) / 打开文件夹 / 重命名 (含断点文件跟随) / 重新下载 / 删除 / 属性
- [x] 框选: 从下往上滑全选、部分滑选、Ctrl 追加、Ctrl+A; 「删除所选 (N)」正确
- [x] 回归: 下载页/详情页/托盘不受影响; `go test` + 渲染测试绿
      (回归时另发现并修复 v0.23.0 误删 `pollBusy` 声明 → 任务列表永不刷新)

## 5. 提交切分 (约定 conventional commits, 先提交积压再开工)

1. `fix(engine): v0.25.5 任务先行 + 批量/确认框/重复添加修复` (现有未提交改动, 先跑全量测试)
2. `feat(engine): v0.26.0-t1 文件库隐藏内部断点状态文件`
3. `feat(client): v0.26.0 文件库 IDM 化 — 排序/打开文件夹/行内按钮开关`
4. `feat(client): v0.26.0 文件右键菜单 + 重命名 + 重新下载`
5. `feat(client): v0.26.0 文件库滑动框选 (rubber-band)`
