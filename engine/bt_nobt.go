//go:build nobt

package engine

// bt_nobt.go — `-tags nobt` 构建变体的 BT 空实现 (镜像服务端 afd 的
// serve_bt_nobt.go 模式)。默认构建 (无 tags) BT 功能完整 —— 本文件只服务
// 两个场景:
//  1. 本机 w64devkit (GCC 15) 的 bigobj COFF 与 Go cgo 不兼容
//     (w64devkit#290), anacrolix 的 cgo 依赖 (go-libutp/go-llsqlite) 在
//     CGO_ENABLED=1 下无法编译, 而 `-race` 强制 cgo —— 并发敏感面 race
//     回归需要 BT 退出模块图: `go test ./engine/ -race -tags nobt -run ...`。
//  2. 极端场景下需要一个不携带 BT 引擎 (纯标准库) 的降级构建。
//
// nobt 下 StartMagnet 如实报错 (不假装成功), 任务模型其余部分不受影响
// (bt/magnet 字段恒零值, status()/launch 的 BT 分支永远不触发)。

import "errors"

// btClient: 占位类型 (engine.go 的 Manager 字段引用它; nobt 下无真客户端)。
type btClient struct{}

// CloseBT: no-op (无共享客户端可关)。
func (m *Manager) CloseBT() {}

// StartMagnet: nobt 构建如实拒绝。
func (m *Manager) StartMagnet(magnetURI, name, outDir string, conns int) (string, error) {
	return "", errors.New("BT/磁力暂不可用 (本构建未含 BT 引擎, -tags nobt)")
}

// btWorker: 永不应被调 (StartMagnet 拒绝创建 bt 任务) — 兜底空实现,
// 让 launch 的分派分支在 nobt 下也能编译。
func (t *task) btWorker(m *Manager, gen int) {}

// btCacheDir / btCleanupCacheDir: nobt 下 BT 缓存目录不存在, Remove 的
// 清理调用安全 no-op (路径约定保持一致, 排查清单时两构建看到相同名字)。
func btCacheDir(outPath string) string  { return outPath + ".afdbt" }
func btCleanupCacheDir(outPath string) {}
