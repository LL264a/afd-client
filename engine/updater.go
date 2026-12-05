package engine

// updater.go — 自动升级的跨平台公共部分。
//
// 待安装的新版 exe 放在程序同目录, 文件名 = 原名 + updateMarker。
// Windows 上由 updater_windows.go 的替换器完成「退出 → 替换 → 重新拉起」,
// 其他平台暂不支持 (引擎层跳过, 不影响编译)。

// updateMarker: 待安装的新版本文件名后缀 (放在 exe 同目录)。
//
// 约定不要改: 下载逻辑 (update.go)、替换器 (updater_windows.go) 和
// 卸载清理都依赖它。
const updateMarker = ".new"
