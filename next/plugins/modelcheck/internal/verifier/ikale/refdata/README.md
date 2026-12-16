# modelcheck 内置参考数据（Ikale 指纹参考库）

本目录的 `bundle.json` 和 `shared_detector.bin.zst` 用 `go:embed` 编进插件二进制（CONTRACTS §164.10），
`version.json` 记录它们的摘要和下载时间。更新方法见 `refdata.go`（`go generate ./internal/verifier/ikale/refdata`，
之后升插件版本）。

| 文件 | 来源 | 大小 | sha256 |
|---|---|---|---|
| `bundle.json` | `https://lm.ikale.io/data/bundle.json` | 9,762 字节 | `d44faef5fed0521c775a231b23e9c058a7b54b9e2adf51ae3c82c7b5c15fc02e` |
| `shared_detector.bin.zst` | `https://lm.ikale.io/data/chunks/<part>`（`bundle.json` 的 `files["shared_detector.bin"]` 列出的分块按顺序拼接，保持发布时的 zstd 压缩） | 5,452,455 字节（约 5.2 MiB） | `106d899190d738afb95c0f8968c62a7f67463cc05542e090fda9cb5abe8bbdab`（解压后 `37c2117e6c96658a23affeb43fffe65504aef3ee50e29fc33c998e99c2e1fda7`） |

- 来源：`https://lm.ikale.io/data/`（Ikale / Dubias 官方发布的参考库，SDK `github.com/Ikaleio/dubias/sdk/go` 默认的数据源）。
- 获取时间：2026-12-16T12:38:02Z（`version.json` 的 `fetched_at`）；参考库自身的构建时间 `built_at` 为 2026-12-14T11:57:33.071Z。
- 许可：**待确认**。数据随 SDK（MIT，见 `third_party/lmfpd/LICENSE`）的默认数据源分发，但数据本身的许可未单独声明；
  SDK 的 MIT 许可是否覆盖这份数据，需要向上游确认后再改写本节。
