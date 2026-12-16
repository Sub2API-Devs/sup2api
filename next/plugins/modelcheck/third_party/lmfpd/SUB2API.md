# lmfpd v0.2.2（薄 fork）

这是 `github.com/Ikaleio/dubias/sdk/go` v0.2.2（MIT，见 `LICENSE`）的原样拷贝，只多了一个文件
`bundle.go`（`LoadBundle`：从内存里的 `bundle.json` 和 zstd 压缩的 `shared_detector.bin` 构造
`Detector`）。上游 SDK 只能从本地目录或 URL 加载参考库，而 modelcheck 插件跑在 Landlock 沙箱里，
既不能读文件也不再联网下载，参考库改为编进插件二进制（`internal/verifier/ikale/refdata`）。

插件的 `go.mod` 用 `replace github.com/Ikaleio/dubias/sdk/go => ./third_party/lmfpd` 指向这里，
import 路径不变。

- 没有拷贝上游的 `cmd/conformance`（跨语言一致性工具，不是库）。
- 升级 SDK：把新版本的库文件（`*.go`、`templates.json`、`go.mod`、`go.sum`、`LICENSE`、`README.md`）
  覆盖到这里，保留 `bundle.go` 和本文件，再跑插件的测试；上游提供从字节加载的接口后删掉本目录和 `replace`。
