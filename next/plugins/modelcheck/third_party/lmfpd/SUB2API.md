# lmfpd v0.2.2（薄 fork）

这是 `github.com/Ikaleio/dubias/sdk/go` v0.2.2（MIT，见 `LICENSE`）的原样拷贝，只多了一个文件
`bundle.go`（`LoadBundle`：从内存里的 `bundle.json` 和 zstd 压缩的 `shared_detector.bin` 构造
`Detector`）。上游 SDK 只能从本地目录或 URL 加载参考库，而 modelcheck 插件跑在 Landlock 沙箱里，
既不能读文件也不再联网下载，参考库改为编进插件二进制（`internal/verifier/ikale/refdata`）。

插件的 `go.mod` 用 `replace github.com/Ikaleio/dubias/sdk/go => ./third_party/lmfpd` 指向这里，
import 路径不变。

上游版本：仓库 `https://github.com/Ikaleio/dubias`，子目录 `sdk/go`，tag `sdk/go/v0.2.2`，commit
`f5eab0c409da9a8253b311f84d742cb5b993cd48`（取自 Go 模块代理 `v0.2.2.info` 的 `Origin`，模块发布时间
2026-12-04T20:24:10Z，模块 zip 的 `h1:nJCavhOnyDzxmSKVY2wpAx+384KIaDwPkDRLTtniBHw=`）。2026-12-16 核对：
除 `bundle.go` 和本文件外，本目录与该版本模块的库文件逐字节相同（`cmd/` 未拷贝）。

参考数据（`internal/verifier/ikale/refdata`）不属于 SDK，按 MIT 许可、已获作者授权随插件再分发（版权方与本目录 `LICENSE` 一致），来源见该目录的 `README.md`。

- 没有拷贝上游的 `cmd/conformance`（跨语言一致性工具，不是库）。
- 升级 SDK：把新版本的库文件（`*.go`、`templates.json`、`go.mod`、`go.sum`、`LICENSE`、`README.md`）
  覆盖到这里，保留 `bundle.go` 和本文件，改写上面的上游版本，再跑插件的测试；上游提供从字节加载的接口后删掉本目录和 `replace`。
