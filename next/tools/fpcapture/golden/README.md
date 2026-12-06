# 官方 Codex CLI 指纹黄金样本的采集

用 `fpcapture` 记录官方 Codex CLI 的网络指纹（WS 与 HTTP），作为辅助进程 `sub2api-codex-cli` 对齐官方的比对基准（设计见讨论串 #27 的 `codex-ws-design.md` §9.1）。样本只含结构化特征，不含令牌。

## 依赖

- Linux，能用 `unshare -rmn`（非特权用户命名空间）、`mount --bind`、`timeout`、`curl`、`base64`。
- 官方二进制：GitHub Release `openai/codex` 的 `codex-x86_64-unknown-linux-musl.tar.gz`，版本尽量对应设计的基线提交。2026-12-06 用的是 `rust-v0.176.0-alpha.25`（= 4a7cc49 加一个只改版本号的提交）。
- 本仓库的两个二进制：
  ```sh
  cd next/tools/fpcapture && go build -o /tmp/fpcapture .
  cd next/deploy/mock-upstream && go build -o /tmp/mock-upstream .
  ```

## 采集

```sh
export CODEX_BIN=/path/to/codex FPCAPTURE_BIN=/tmp/fpcapture MOCK_BIN=/tmp/mock-upstream
sh next/tools/fpcapture/golden/run-all.sh /tmp/golden     # 全部场景，最后 annotate
sh next/tools/fpcapture/golden/capture.sh ws-direct /tmp/out  # 单个场景
```

`capture.sh` 在私有网络命名空间里运行官方二进制，过程如下：
- `chatgpt.com` 解析到 127.0.0.1，fpcapture 在 443 端口按 SNI 签证书并终结 TLS，然后转发给 mock-upstream；
- 3128 端口是 HTTP CONNECT 代理，1080 端口是 SOCKS5 代理；
- 登录态是假的 `auth.json`；
- 整个过程不出本机。

场景列表、默认信任方式（`TRUST=system`：不设 CA 环境变量，保持官方 HTTP 的 native-tls）和 `TRUST=codex-ca` 的区别见脚本头部注释。

## 比对

```sh
fpcapture compare -only /backend-api/codex/responses golden.json candidate.json
```

比对规则：
- 不比 key、令牌、时间戳和加盐 id 的值，只比它们的形状；
- `client_metadata` 只比键集合；
- golden 里 `tls_extension_order_random` 列出的 JA4（rustls 每条连接随机扩展顺序）只比扩展集合，不比 JA3。

`-only` 把范围限定在 responses 端点。官方的辅助请求（plugins、mcp、models）本身有不确定的差异，不适合比对。

采到的样本、关键指纹和发现：项目共享目录 `thread27/golden/README.md`。
