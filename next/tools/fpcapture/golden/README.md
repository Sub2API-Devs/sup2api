# 官方 Codex CLI 指纹黄金样本的采集

用 `fpcapture` 记录官方 Codex CLI 的网络指纹（WS 与 HTTP），作为辅助进程 `sub2api-codex-cli` 对齐官方的比对基准（设计见讨论串 #27 的 `codex-ws-design.md` §9.1）。样本只含结构化特征，不含令牌。

## 依赖

- Linux，能用 `unshare -rmn`（非特权用户命名空间）、`mount --bind`、`timeout`、`curl`、`base64`。
- 官方二进制：GitHub Release `openai/codex` 的 `codex-x86_64-unknown-linux-musl.tar.gz`，版本对应设计的基线。现在的基线是正式版 `rust-v0.174.0`（2026-12-06 重采）；之前用的是 `rust-v0.176.0-alpha.25`（= main 的 4a7cc49 加一个只改版本号的提交），那批样本保留作对照。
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

### 交互 TUI（现行比对基准）

插件默认模拟官方交互 TUI（originator `codex-tui`），所以比对基准是 TUI 的样本：

```sh
export CODEX_BIN=/path/to/codex-package/bin/codex   # 官方独立安装包 codex-package-<target>.tar.gz 解开后的入口
MODE=tui sh next/tools/fpcapture/golden/run-all.sh /tmp/golden   # 全部场景写到 /tmp/golden/codex-tui/，带 .requests.json
```

- `MODE=tui` 由 `tui-drive.py` 在伪终端（`TERM=xterm-256color`、48×160）里启动 TUI，回应 crossterm 的终端查询，等输入框出现后以 bracketed paste 粘贴提示词、回车，等 mock 上的请求停止 5 秒后按两次 Ctrl-C 退出。
- TUI 默认启动共享的后台 app server（daemon），它要求官方安装包的目录布局（`bin/codex` 旁边有 `codex-package.json`），所以 `CODEX_BIN` 要指向安装包里的 `bin/codex`，单独的二进制不行。脚本结束时停掉 daemon。
- 配置里预先信任工作目录、把“试用新模型”提示记为已回答（`notice.model_migrations`），相当于用户早已关掉的首次启动界面。
- `SAVE_REQUESTS=1`（`run-all.sh MODE=tui` 默认打开）另外保存 `SCENARIO.requests.json`：mock 收到的 Codex 后端请求（头和完整请求体，mock 的记录上限调到 16 MiB，`MOCK_MAX_RECORDED_BODY`）。里面只有这次采集临时造的假令牌。候选回放用它作为下游输入。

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

## 候选（我们这一侧）

`candidate.sh` 用同样的命名空间和 fpcapture 采我们这一侧：codex 插件生成的请求经核心的传输桥（`clitransport`）交给辅助进程 `sub2api-codex-cli` 发出。插件的输入是官方客户端在 golden 里实际发出的请求（`SCENARIO.requests.json`），所以比出来的差异就是插件、核心和辅助进程改动的部分。全部场景都支持。

```sh
cd next/server && go test -c -o /tmp/driver ./internal/clitransport
cd next/codex-cli && cargo build --release --locked
export HELPER_BIN=$PWD/next/codex-cli/target/release/sub2api-codex-cli FPCAPTURE_BIN=/tmp/fpcapture MOCK_BIN=/tmp/mock-upstream DRIVER_BIN=/tmp/driver
# 可选：STATE_BIN（插件 internal/codex 的测试二进制，不设时 candidate-all.sh 现编）
sh next/tools/fpcapture/golden/candidate-all.sh /tmp/golden/codex-tui /tmp/cand     # 全部场景，结果在 /tmp/cand/compare.txt
sh next/tools/fpcapture/golden/candidate-all.sh /tmp/golden/codex-tui /tmp/cand ws-tool  # 单个场景
```

- `candidate-all.sh` 对每个场景：用 `TestDumpFingerprintCandidate` 把官方请求转成插件的 relay（每条官方连接一条：WebSocket 的每条消息各走一次插件，握手头取第一条消息的；被上游拒绝的握手按预热生成头；POST 一次一条），再由 `candidate.sh` 回放，最后 `compare -socks-http-proxy -only` responses 端点和 `wham/accounts/check`。
- 辅助进程 `serve` 的按账号状态只存在插件的 `codex-state.sock`（0.7.7 起，没有本地兜底）：`candidate.sh` 用插件测试二进制里的 `TestFingerprintStateService`（内存存储）在临时目录开这个 socket，再以 `PLUGIN_UNIX_SOCKET_DIR` 指给辅助进程。
- 驱动（`TestFingerprintCandidateDriver`）按连接顺序回放；续发消息的 `previous_response_id` 换成这条连接实际拿到的 id（真实下游客户端也是这样接续的）。
- `-socks-http-proxy`：官方 HTTP 客户端没开 socks，对 `socks5h://` 代理发 HTTP CONNECT，我们走真 SOCKS5。只有代理看得到这一跳，上游看不到（用户决定的已知差异），比对时只比目标地址。

采到的样本、关键指纹和发现：项目共享目录 `thread27/golden-0.174.0/README.md`（旧基线在 `thread27/golden/`）。
