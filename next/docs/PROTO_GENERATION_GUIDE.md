# 重新生成插件协议代码

插件协议定义在 `next/sdk/proto/sub2api/plugin/v1/*.proto`，生成的 Go 代码在 `next/sdk/gen/pluginv1/`（已提交，平时不需要生成）。改了 `.proto` 之后才需要重新生成。

## 工具

- [buf](https://github.com/bufbuild/buf/releases) CLI（需在 `PATH` 中；仓库基准版本为 `buf 1.47.2`）
- `protoc-gen-go`（`v1.31.0`）、`protoc-gen-go-grpc`（`v1.2.0`），需在 `PATH` 中：

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.31.0
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.2.0
```

## 生成

```bash
cd next/sdk
buf generate
```

配置见 `next/sdk/buf.yaml` 与 `buf.gen.yaml`。生成后检查 `git diff next/sdk/gen`：生成器版本注释（文件头的 `protoc-gen-go vX`）应与原文件一致，否则说明本地插件版本不同，会产生无关的大段改动。

## 改了 RPC 之后

`PlatformService` 等服务新增方法后，还要同步：

- `next/server/internal/core/ports_plugin.go` 的接口
- `next/server/internal/plugin/grpcruntime/adapters.go` 的适配器（选择调用类别与超时）
- `next/sdk/pluginsdk` 中插件侧的可选接口与 `serve.go` 的分发
- 所有实现这些接口的测试 fake（`go build ./... && go vet ./...` 会把遗漏的全部报出来）

新增方法应当是可选的：插件不实现时返回 `codes.Unimplemented`，核心据此降级，旧插件无需重新构建。若修改或删除既有 RPC/消息语义、属于不兼容的插件契约变更，必须按 [CONTRACTS.md](CONTRACTS.md) §112.10 同步递增 `next/runtime-contract` 的 `HostAPIVersion`（现为 `11`，`sdk/protocol.HostAPIVersion` 直接引用它）或 `next/sdk/protocol` 的 `ProtocolVersion`（现为 `4`），并更新 `FirstCoreVersion` 与第一方插件的 `hostCompat`。
