# 官方 Codex 客户端指纹黄金样本的采集与比对

用 `fpcapture` 记录官方 Codex 客户端（`openai/codex`）的网络指纹（TLS ClientHello JA3/JA4、HTTP 请求头顺序与大小写、zstd 编码、WebSocket 帧与压缩），作为传输桥 `sub2api-codex-cli`（现由独立服务 `next/hubs/codex` 托管运行，对齐 `codex-rs` `rust-v0.180.0`）的比对基准。样本只含结构化特征，不含真实令牌。

## 依赖

- Linux，能用 `unshare -rmn`（非特权用户与网络命名空间）、`mount --bind`、`timeout`、`curl`、`base64`。
- 官方二进制：GitHub Release `openai/codex` 的 `codex-x86_64-unknown-linux-musl.tar.gz`（或交互 TUI 所需的独立安装包 `codex-package-<target>.tar.gz`）。现行 `sub2api-codex-cli` 代码对齐基线为 `rust-v0.180.0`（macOS/Windows 身份与自定义 CA 走 `rustls 0.23.46 + aws-lc-rs + X25519MLKEM768` HTTP/2，Linux CLI 身份走静态编译 OpenSSL HTTP/1.1；早期 Linux TUI 抓包样本按 `rust-v0.174.0` / `rust-v0.178.0` 采集保留作对照）。
- 本仓库的两个测试辅助二进制：
  ```sh
  cd next/tools/fpcapture && go build -o /tmp/fpcapture .
  cd next/deploy/mock-upstream && go build -o /tmp/mock-upstream .
  ```

## 采集官方样本

```sh
export CODEX_BIN=/path/to/codex FPCAPTURE_BIN=/tmp/fpcapture MOCK_BIN=/tmp/mock-upstream
sh next/tools/fpcapture/golden/run-all.sh /tmp/golden         # 全部场景，最后 annotate
sh next/tools/fpcapture/golden/capture.sh ws-direct /tmp/out  # 单个场景
```

`capture.sh` 在私有网络命名空间里运行官方二进制，全过程不出本机：
- `chatgpt.com` 等域名解析到 `127.0.0.1`，`fpcapture` 在 `443` 端口按 SNI 动态签发证书并终结 TLS，再转发给 `mock-upstream`；
- `3128` 端口是 HTTP CONNECT 代理，`1080` 端口是 SOCKS5 代理；
- 登录态使用采集脚本临时生成的假 JWT `auth.json`。

### 交互 TUI 模式（`MODE=tui`）

采集官方 Linux 交互 TUI（`originator: codex-tui`）样本时：

```sh
export CODEX_BIN=/path/to/codex-package/bin/codex   # 官方独立安装包 codex-package-<target>.tar.gz 解开后的入口
MODE=tui sh next/tools/fpcapture/golden/run-all.sh /tmp/golden   # 输出到 /tmp/golden/codex-tui/，附 .requests.json
```

- `MODE=tui` 由 `tui-drive.py` 在伪终端（`TERM=xterm-256color`、48×160）里启动 TUI，回应 `crossterm` 的终端查询，等输入框出现后以 bracketed paste 粘贴提示词并回车，待 `mock-upstream` 请求静默 5 秒后按两次 Ctrl-C 退出并停掉后台 `app-server` daemon。
- `SAVE_REQUESTS=1`（`run-all.sh MODE=tui` 默认打开）额外保存 `SCENARIO.requests.json`（`mock-upstream` 收到的请求头与完整请求体，仅含本次采集临时造的假令牌）。

场景列表、默认信任方式（`TRUST=system`：不设 CA 环境变量，保持 Linux 官方 HTTP 的 `native-tls` 栈）与 `TRUST=codex-ca`（强制 `rustls`）的区别见 `capture.sh` 头部注释。

## 比对

```sh
fpcapture compare -only /backend-api/codex/responses golden.json candidate.json
```

比对规则：
- 不比 key、令牌、时间戳和加盐 ID 的具体值，只比格式形状；
- `client_metadata` 只比键集合；
- `golden.json` 里 `tls_extension_order_random` 标记的 JA4（`rustls` 每条连接随机打乱 TLS 扩展顺序）只比扩展集合，不比 JA3。

`-only` 将比对范围限定在 `/backend-api/codex/responses`（或 `/backend-api/wham/accounts/check`）等确定性端点。

## 候选回放（`sub2api-codex-cli` 传输桥侧）

自 `codex` `0.9.0` 起，线协议整形与会话状态（`wiredisguise` / `simstate`）及 `sub2api-codex-cli` 进程监管已整体迁入独立服务 `next/hubs/codex`（`codex-hub`），外层 `next/plugins/codex` 瘦身为纯协议适配插件（不再内置 `codex-state.sock` 或 `TestDumpFingerprintCandidate`）。

`candidate.sh` 与 `candidate-all.sh` 在同样的私有命名空间中启动 `sub2api-codex-cli serve`，由桥接回放驱动 `TestFingerprintCandidateDriver`（`next/server/internal/clitransport`）按连接顺序把预先录制好的上游中继 JSON（`RELAY_DIR/SCENARIO.json`）送入 `sub2api-codex-cli` 并经 `fpcapture` 抓包比对：

```sh
cd next/server && go test -c -o /tmp/driver ./internal/clitransport
cd next/codex-cli && cargo build --release --locked
export HELPER_BIN=$PWD/next/codex-cli/target/release/sub2api-codex-cli
export FPCAPTURE_BIN=/tmp/fpcapture MOCK_BIN=/tmp/mock-upstream DRIVER_BIN=/tmp/driver RELAY_DIR=/path/to/relays
sh next/tools/fpcapture/golden/candidate-all.sh /tmp/golden/codex-tui /tmp/cand     # 全部场景，结果写入 /tmp/cand/compare.txt
sh next/tools/fpcapture/golden/candidate-all.sh /tmp/golden/codex-tui /tmp/cand ws-tool  # 单个场景
```

- 驱动（`TestFingerprintCandidateDriver`）按 `connections` 顺序回放 HTTP 请求与 WebSocket 帧；同一连接内续发消息的 `previous_response_id` 自动替换为当前连接上一轮实际拿到的响应 ID。
- `-socks-http-proxy`：官方 Linux CLI HTTP 客户端在特定配置下对 `socks5h://` 代理的行为与真 SOCKS5 握手存在代理跳差异（上游不可见），比对时仅核对目标地址。
