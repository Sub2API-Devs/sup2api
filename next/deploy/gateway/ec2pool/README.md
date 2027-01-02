# ec2pool 部署记录

ec2pool（AWS us-west-2，x86_64）上的 sup2api 是一个独立集群，和 ovh/clicodeplus 集群不共用数据库。同一台机器上还有 sakura-2api、cli-proxy-api、antigravity 和 kin 容器，与 sup2api 无关，操作时不要碰。

## 现状（2026-12-31 起）：ec2pool（32.191.20.99）Caddy 反代至内网 `10.60.1.7:18080`，网关托管单节点，网关 0.1.141、核心 0.3.35；codex 0.9.10、grok_build 0.4.2、antigravity 0.1.2（三个薄插件经纯内网 HTTP 分别对接同机独立单实例 `codex-hub` `:18900`、`grok-hub` `:18910`、`antigravity-hub` `:18920`）、modelcheck 0.3.8、moderation 0.16.4、openai 0.7.3、anthropic 0.6.4、gemini 0.6.2（另预装 dynweight 0.9.3、newapi 0.3.2、sub2api 0.3.2 等 5 个未启用插件）

- 目录 `10.60.1.7:/opt/sup2api-gw`，compose 项目 `sup2api-gw`。
  - `node-a`（容器 `sup2api-gw-a`，主节点，`18080`），镜像 `sup2api-gateway:
    - 资源上限（2026-12-31 起，`compose.yml` 的 `x-node`）：`mem_limit: 8g`、`cpus: "4.0"`、`SUB2API_PLUGIN_MAX_MEMORY_MB=2048`（此前为 `3g`、`1.0`、`1024`）。
  - `releases`（`sup2api-gw-releases`，caddy，`https://sup2api-gw-releases/sup2api` 提供 `publish/sup2api/`）：节点配置的 `release_origin`，离线导入核心清单用。
  - 证书是本机自签的 Ed25519 CA（`certs/`），SAN 为容器名；`config/node-a.json`：`cluster_id` = `sup2api-ec2pool`。
  - `.env`（0600）：同机 `sup2api-pg-1`（PostgreSQL 16）、`sup2api-redis-1`（Valkey 9，DB 0）、`SUB2API_MASTER_KEY` 与引导管理员。
- 目录 `10.60.1.7:
  - 存储隔离：复用 `sup2api-pg-1` 的独立 schema `codex_hub` 与 `sup2api-redis-1` 的独立 `DB 1`（键前缀 `cxh:`）。
  - 其他：
    - `stop_grace_period: 30s`，停机排空请求最多约 20 秒。
- 目录 `10.60.1.7:
  - 存储隔离：独立 PG schema `grok_hub`，Valkey `DB 1`（键前缀 `gkhub:`）；持久卷 `./state:/app/state`（`10001:10001`，`0700`）。
- 目录 `10.60.1.7:
  - 存储隔离：独立 PG schema `antigravity_hub`，Valkey `DB 1`（键前缀 `aghub:`）；持久卷 `./state:/app/state`（`10001:10001`，`0700`）。
- 入口：`ec2pool`（`32.191.20.99`）宿主机 systemd Caddy 的 `/etc/caddy/sup2api-customer.caddy`（`sub2api-customer.sakura-api.com`、`sup2api.32.191.20.99.nip.io`、`https://sup2api.32.191.20.99.sslip.io`）反代到 `10.60.1.7:18080`。主 Caddyfile 是 `admin off`，`systemctl reload caddy` 会失败，改配置要 `restart`（会断开同一个 Caddy 上其他站点的连接）。
- 内置插件签名密钥：核心自动读 `builtin/trust.pub`（sha256 `2214b9b910e6ff93bc550ea004c9d75c488146f8eef31f739f83ee7113ca03ad`），本机构建的内置包用 `ec2pool:/opt/sup2api-gw/keys/plugin-sign/sup2api-ec2pool-2026.key` 签名。

## 2026-12-31 核心 0.3.35、三套独立 Hub 与 codex 0.9.10、grok_build 0.4.2、antigravity 0.1.2、moderation 0.16.4 按序升级（含 sup2api-gw-a 内存上限放宽）

- 代码与产物（`ec2pool:/opt/sup2api-gw/stage/own-0.3.35/`，worktree `ec2pool:/opt/sup2api-gw/src0335`）：源码 `9ba3ce750de84a01332cca9a3efd9078e10cda82`（`develop` PR #135 合并提交，含 PR #132 `38fe93de1`、PR #133 `c282159a2`、PR #134 `716a4cd4d`，与 server 集群同一提交）。
  - `bin/sub2api` `4bdf6de9a9da9a65a7446e05e6315b61ada068193786bc9bbfa175182c55240f`、`bin/sub2api-plugin` `5ade06d4b2c1dcbdfa8f18682a0421d5e518819ee6f62e8edd2388d6307a425c`，与 server 集群逐字节一致。
  - 打包（`index-main` 与 `index-develop` `released-check --strict` 全过）并以 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 4 个双架构插件，内容摘要与 server 集群一致：`moderation-0.16.4.s2plugin`（文件 sha256 `a994c5a0b6a8b24ea92cd5d030bc9913087f7737c08b83866beb2659812d93f4`，内容摘要 `8e62553a0f8ced06e577aad51acd0942bd0c349abf0c2dfe247a2656e224c5b4`）、`codex-0.9.10.s2plugin`（文件 `3a58bcd0c661bede8dbbdadd6f0466550c571f03f235d29bc786784208350bf9`，内容 `01c1e431b0c584ff3ace8e16960c8405f5c4246eb25bc6591d6dd6b90ef2b8e1`）、`grok_build-0.4.2.s2plugin`（文件 `689d38dc7d470cbf13b35e53d4f1fd785851592cd6d8dcaffe38763fc3dd39f4`，内容 `20063c7c029ae4eb9b85aceae22bb00a13d7513bc7d8dda7b6b021f8050715c5`）、`antigravity-0.1.2.s2plugin`（文件 `81319c679300dad09675ce38d9344445d0aaebf79758eb06fbf9982f471aa9d4`，内容 `b92bf2a43b1d27be7af5898122044778f480c922611be93f408ef89d9cada3c0`）。
  - 其余 9 个内置包（`anthropic 0.6.4`、`dynweight 0.9.3`、`gemini 0.6.2`、`mailer 0.3.1`、`modelcheck 0.3.8`、`newapi 0.3.2`、`openai 0.7.3`、`sub2api 0.3.2`、`typesafe 0.3.1`）及 `install-only.txt`、`trust.pub`、`trust.keyid` 自 `own-0.3.34` 逐字节复用（`COMPARE-REUSED-9-OK`），并与线上 `public.plugin_versions.package_sha256` 比对一致（`EC2POOL_13_BUILTIN_DB_DIGEST_CHECK_OK`）；13 个内置包全部通过 `sub2api-plugin verify`。
  - 打包清单 **`8ed922ccb369d12bbf19590983e047ee16900afb8ac313805fd0f8c43542b28b`**（release `core-v0.3.35`，bundle `591c0e4f21b1f71f3f82015691a1b8b70e64eb7898ab724c160a7f04770270db`），Host API 11，schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条迁移）不变。运行机核验归档在 `10.60.1.7:/opt/sup2api-gw/rel0335/`。
- 升级前备份（`10.60.1.7`，数据库备份 `0600` 并经 `pg_restore --list` 与 `sha256sum` 校验）：
  - `sup2api` 主库 `/opt/sup2api-gw/backups/sup2api-pre-0.3.35-20261230T162205Z.dump`（212M，944 条，sha256 `5ea9b914c23226fec27a10f613602ce5f18e003137bdda1bfbcea2e1f23c288e`）；网关 compose 配置 `/opt/sup2api-gw/compose.yml.bak-20261230-pre-0335`。
- 按序切换与核验（北京时间 00:31–00:38 / UTC 2026-12-30 16:31–16:38）：
  2. 放宽 `sup2api-gw-a` 的资源上限，防止并发大请求耗尽内存：`/opt/sup2api-gw/compose.yml` 的 `x-node` 改 `cpus: "1.0"` → `"4.0"`、`mem_limit: 3g` → `8g`、`SUB2API_PLUGIN_MAX_MEMORY_MB: "1024"` → `"2048"` 并重建容器，实核 `Mem=8589934592`、`NanoCPUs=4000000000`，宿主机空闲内存 53 GiB 以上。
  3. 导入清单 `8ed922cc…`，`primary-first-v1` 预检 0 阻断（`expected_revision: 90`），计划 **`4bfbd0f3c1b849681473d7f71b016795`** 将 `node-a` 升至核心 **0.3.35**：停服窗口本机 `18080/readyz`（`00:33:27.8–00:33:32.3`）与公网 `sslip`（`00:33:27.9–00:33:32.4`）均为 **4.5 秒**。内置收敛依次升级 **antigravity 0.1.2**（rollout `#103`）、**codex 0.9.10**（`#104`）、**grok_build 0.4.2**（`#105`）与 **moderation 0.16.4**（`#106`）；8 个启用插件全部 `active`、`restarts: 0`，`GET /api/v1/settings/gateway` 的 `max_request_body_mb` 为默认值 256。
  5. 计费冒烟：短暂启用 `#105`，分组 1 临时密钥 `#120`（已删 `204`，残留 0）本机与公网流式与非流式 `/v1/responses`（`gpt-6.3-astra`）4/4 `200`、`billed`（`codex@0.9.10`，使用记录 `#842083`–`#842086`，账本 `#1936313`–`#1936316` 与余额差值 `0.00121600` 精确闭合），随后把 `#105` 恢复为 `disabled`；`GET /api/v1/me/api-keys` 的 `live` 由全 0 更新为 `rpm 4 / tpm 72 / concurrency 0`。
- 回退：
  - 核心与插件无数据库迁移。4 个升版插件都兼容核心 `0.3.34`，可直接用 `core-v0.3.34` 清单 `801751a6c6d38300f664029ca82f9519a89a9bf099aff9ffbf76ce48a15ce00d` 建 `primary-first-v1` 反向计划；需要时再用 `POST /api/v1/plugins/<key>/upgrade` 把 `codex`、`grok_build`、`antigravity`、`moderation` 切回 `0.9.9`、`0.4.1`、`0.1.1`、`0.16.3`。

## 2026-12-30 核心 0.3.34、三套独立 Hub（纯子程序版 codex-hub / grok-hub / antigravity-hub）与 codex 0.9.9、grok_build 0.4.1、antigravity 0.1.1 按序升级

- 代码与产物（`ec2pool:/opt/sup2api-gw/stage/own-0.3.34/`，worktree `ec2pool:/opt/sup2api-gw/src0334`）：源码 `664df7b1e80ea8fbcb9702f39c43865d78a8e13b`（`develop`，含 PR #129 `896297aaa` 与 PR #130 `664df7b1e`）。
  - `bin/sub2api` `3e809091c7d5339a50e0bc8cbe37e3e24496034fc2b14a99fd4f3a53f1890c25`、`bin/sub2api-plugin` `c81b779c6d6f834c452a7950b559714d1af714002b549991b3adfe5dc4aa81c7`。
  - 打包（`SKIP_DB_CHECK=0` 连真实 PostgreSQL 16 校验通过，`index-main` 与 `index-develop` `released-check --strict` 全过）并以 `sup2api-ec2pool-2026`（`trust.pub` `2214b9b9…03ad`）签名 3 个双架构薄插件（不含 CLI）：`codex-0.9.9.s2plugin`（文件 sha256 `8b3ae91ed3573fdb79da20b756a7183105ff02f5995d737bc1b317841db5345c`，内容摘要 `dcdf0665e19176a49251c6c7f84857deb46b21cde69aa656df203363ba5fe399`）、`grok_build-0.4.1.s2plugin`（文件 `0deb2940f470b3416f349d184dd4a71e3efbdc8b9ce2101b6f9af86ed8596f9b`，内容 `6491c3edbe6ecbade7f624a0090674a9f4ca10048a704fdf54e61ec87cf33a76`）、`antigravity-0.1.1.s2plugin`（文件 `cf2de7abf2e4d9e67edaaad6afd6c43fe259023ef76e62a05945c9cd98186a37`，内容 `6fcee087aaf487d859d7e6a7e3d29b4aba34a58b42f007291d763b9eb2bad385`）。其余 10 个内置包及 `install-only.txt`、`trust.pub`、`trust.keyid` 自 `own-0.3.32` 逐字节复用（`COMPARE-REUSED-10-OK`），13 个内置包全部通过 `sub2api-plugin verify`。
  - 打包清单 **`801751a6c6d38300f664029ca82f9519a89a9bf099aff9ffbf76ce48a15ce00d`**（release `core-v0.3.34`，bundle `55278846ce181944aa69cb83690b1182bbb5edefe9c56c805caded7fce757c80`，18 个文件，约 254 MiB），Host API 11，schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（138 条迁移）不变。运行机核验归档在 `10.60.1.7:/opt/sup2api-gw/rel0334/`。
- 升级前备份（`10.60.1.7`，全部 `0600` 并经 `pg_restore --list` 与 `sha256sum` 校验）：
  - `sup2api` 主库 `/opt/sup2api-gw/backups/sup2api-pre-0.3.34-20261230T110923Z.dump`（221,342,795 字节，847 条 / `TABLE DATA` 123 条，sha256 `2a19105a35858ff2284ab8c8e67539f511926976ec5d63cf19417c09dbac03e5`）。
- 升级前实库核正：
  - 96 个未删除（`deleted_at IS NULL`）的 `codex_*` 账号在 `sup2api` 侧 96/96 都有非空 `proxy_id`，与 `codex_hub.gpt_accounts` 的 96/96 非空 `proxy_enc`（74 个 `socks5`、12 个 `https`、10 个 `http`，`id:md5(proxy_enc)` 聚合摘要 `0966075fffea1f8d78f21ce355ce45c0`）一一对应。#133 查到的那个 `proxy_id` 为空的 `active` `codex_device` 账号是 `2026-11-20` 已软删除的旧行（`accounts.id = 52`，当时的查询没有排除软删除）。
  - 最后一个启用账号 `#76` 已在 `06:01:01 UTC` 被整点 `modelcheck` 检出上游降级并置为 `auto_disabled`；升级前未删除账号为 `0 active` / `33 auto_disabled` / `63 disabled`，近 30 与 60 分钟外部业务请求均为 0，`grok_*` 与 `antigravity_*` 账号均为 0。
- 按序切换与核验（北京时间 19:19–19:28 / UTC 11:19–11:28）：
  4. 账号与计费冒烟：`#105`、`#106`、`#76` 的账号测试（`gpt-6.3-astra`）均 `200 ok`，停用状态不变；短暂启用 `#105`，分组 1 临时密钥（`#119`，已删 `204`）本机与公网流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.9.9`，使用记录 `#841789`–`#841792`，账本 `#1936309`–`#1936312` 与余额差值 `0.00118400` 精确闭合），随后把 `#105` 恢复为 `disabled`。升级前后 96 个账号状态分布、4 项 `settings` MD5、100 条额度快照、138 条迁移记录一致。
- 回退：
  - 核心与插件无数据库迁移。三个薄插件声明 `hostCompat >=0.3.34 <0.4.0`，核心回退到 `0.3.32` 前先执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.9.7"}`、`POST /api/v1/plugins/grok_build/upgrade {"version":"0.3.3"}` 与 `POST /api/v1/plugins/antigravity/disable`，再用 `core-v0.3.32` 清单 `881d8f46b4511d9ede5ec7e5e6858f7403589bb26858cb298b47839fdf8cb6d3` 建 `primary-first-v1` 反向计划。

## 2026-12-29 核心 0.3.32、codex 0.9.7 与单二进制内嵌 codex-hub 按序升级（移除 codex-hub 禁用状态与调用拦截、删除遗留 Go 直连）

- 按序切换与核验（北京时间 17:21–17:29 / UTC 09:21–09:29）：
  2. 预检 `primary-first-v1` 零阻断（`expected_revision: 86`），计划 `61a0ebc5efb806d14b5e4cfc80c7a782`（`17:22:21.8–17:22:37.4`）将 `node-a` 升至核心 **0.3.32**，本机 `18080/readyz` 停服窗口 **7.5 秒**（`17:22:29.7–17:22:37.2`）、公网 `sslip` **7.7 秒**（`17:22:29.5–17:22:37.2`），内置同步（rollout `#99`）升至 **codex 0.9.7**（7 个启用插件全部 `active`、`restarts: 0`，5 个未启用插件保持 `installed`）。

## 2026-12-29 核心 0.3.31、codex 0.9.5 与内网 HTTP `codex-hub` 单实例部署及 96 个存量 Codex 账号全量迁移

- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.31-codex095-20261228T173917Z.dump`（224,068,212 字节，0600，`pg_restore --list` 862 行，sha256 `a3718404fa6b9a953ecd4273418b3e862a434c29ddbda3f02a123cddaa75210c`），以及 `backups/codex-0.9.5-pre/codex-accounts-rollback.json`（0600，96 个未删除 Codex 账号与旧插件配置原始密文快照）、`compose.yml.bak`、`node-a.json.bak`。
- 回退：无核心数据库迁移；如需回退至本地直连 `0.3.30` + `codex 0.8.15`，可在 `10.60.1.7` 运行 `/opt/sup2api-gw/backups/codex-0.9.5-pre/codex-ec2-migrate rollback-sup2api` 原子恢复 `plugins.config_enc` 与 96 个账号原始密文，再用 `0.3.30` 清单 `a8f3f90f419023e243e8e861b20048c0588d2d789050edd098f65c1dab7c5d9c` 建 `primary-first-v1` 反向计划。

## 2026-12-25 核心 0.3.30、codex 0.8.11 与 modelcheck 0.3.8（无迁移，primary-first-v1，本机构建；单客户端特征全链路收敛、内置粘性规则去模型维度与单账号串行探测）

- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.30-20261224T165953Z.dump`（234,967,122 字节，0600，`pg_restore --list` 813 行 / `TABLE DATA` 117 条，sha256 `f29facb93aaf2237f07e1496c6a06f9893783c84367e552f6aa6cf810b30703d`）。
- 切换与核验（北京时间 01:04–01:05）：预检 `primary-first-v1` 零阻断（revision 82 → 84）；计划 `70a8973f1144fb41567b1648babb820d` `01:04:40.2–01:04:55.2`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`01:04:47.8–01:04:55.2` 本机 / `01:04:47.6–01:04:55.2` 公网）；内置同步（rollout `#92`、`#93`）自动将 `codex` 升至 **0.8.11**、`modelcheck` 升至 **0.3.8**。切换后网关 0.1.141、核心 **0.3.30**，7 个启用插件全部 `active`、`restarts: 0`（anthropic 0.6.4、codex 0.8.11、gemini 0.6.2、grok_build 0.3.3、modelcheck 0.3.8、moderation 0.16.3、openai 0.7.3），5 个 install-only 插件保持 `installed`；存量 73 条非空额度窗口、账号状态分布与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#113`，已删 `204`）双入口流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.11`，账本 `#1932895`–`#1932898` 与余额扣减 `0.00121600` 精确闭合），`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`，新增事件死信 0 条、`audit_logs` 后台 `plugin.account_request` 刷屏 0 条，日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0330/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.30/`。
- 回退：无迁移，`codex 0.8.11` 与 `modelcheck 0.3.8` 均兼容 `0.3.29`；单退插件可执行 `POST /api/v1/plugins/{codex,modelcheck}/upgrade` 分别切回 `0.8.10`/`0.3.7`（零停机），或直接用 `0.3.29` 清单 `e0cb4ae95a64ce68f36f544ef0f712487dd4ea8a7281d0627446a876faddea6b` 建 `primary-first-v1` 反向计划。

## 2026-12-24 核心 0.3.29（无迁移，primary-first-v1，本机构建；账号准入通过后才写会话绑定、换号后被限流拒绝不再盖掉前面的错误及统一 HTTP 与原生 WebSocket 收尾）

- 代码：`develop` `23662ca004`（PR #107 合并提交，合入 PR #105 `89a5676c58` 与 PR #106 `288f3fda56`，与 server 集群同一提交），worktree `ec2pool:/opt/sup2api-gw/src0329`、`stage/own-0.3.29/`；`bin/sub2api` `2a074d6768fbce17653f5d8bf27ac62efbe54357adcea1aea0bae72ecec9bb0b`、`bin/sub2api-plugin` `e95f1847b43f39fce885edda1740fbe96ade31757f06809d31548eb0dfbf6373`（均与 server 逐字节一致）；前端 `typecheck` + `build`、真实 PG 16 全量 `./internal/gateway/...`、`./internal/core`、`./internal/store/gormguard` `CGO_ENABLED=1 go test -race`（零 SKIP）、`released-check --strict`（`index-main`、`index-develop`）与 17 个第一方插件 `HOST-VALIDATE-17-OK` 全过。全部 12 个已签名内置 `.s2plugin` 自 `own-0.3.28` 逐字节复用（`COMPARE-REUSED-12-OK`，`sup2api-ec2pool-2026` 签名，`trust.pub` `2214b9b9…03ad`）。清单 **`e0cb4ae95a64ce68f36f544ef0f712487dd4ea8a7281d0627446a876faddea6b`**（release `core-v0.3.29`，bundle `b2eb9d124729b1efb906ff21aac1df6075f02d8cb86359f2ef76647e08048a19`），strategy rolling，schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（迁移 138 条）不变。
- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.29-20261224T135749Z.dump`（234,878,499 字节，0600，`pg_restore --list` 819 行 / `TABLE DATA` 117 条，sha256 `0bd28d687fa73cffcc96f8ceef0fcad3453ad9ab11907bd6330d425366fc6c81`）。
- 切换与核验（北京时间 22:07–22:08）：预检 `primary-first-v1` 零阻断（revision 80 → 82）；计划 `556d40bcea69e5edea8c856d2be48cf7` `22:07:33.9–22:07:49.4`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`22:07:41.7–22:07:49.3` 本机 / `22:07:41.6–22:07:49.2` 公网）。切换后网关 0.1.141、核心 **0.3.29**，7 个启用插件全部 `active`、`restarts: 0`（anthropic 0.6.4、codex 0.8.10、gemini 0.6.2、grok_build 0.3.3、modelcheck 0.3.7、moderation 0.16.3、openai 0.7.3），5 个 install-only 插件保持 `installed`；存量 73 条非空额度窗口、账号状态分布与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#112`，已删 `204`）双入口流式与非流式 `/v1/responses` 4/4 `200`、`billed`（`codex@0.8.10`，账本 `#1932557`–`#1932560` 与余额扣减 `0.00121600` 精确闭合），`5xx = 0`、`429 = 0`、`401 = 0`、`499 = 0`，新增事件死信 0 条、`audit_logs` 后台 `plugin.account_request` 刷屏 0 条，日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0329/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.29/`。
- 回退：无迁移、内置插件版本未变，可直接用 `0.3.28` 清单 `7a241ac9f93cbe045a94626ca5244f379811c4e30140ba82da56913910ef9472` 建 `primary-first-v1` 反向计划。

## 2026-12-24 核心 0.3.28（自 0.3.26 跨版本升级，无迁移，primary-first-v1，本机构建；粘性命中单账号快路径与 200ms 可用性缓存先复核、解绑前现查、大请求准入字节上界快路径、清单 `protocolSwitches` 计数开关、UI SDK 4.6.0，以及 anthropic 0.6.4、codex 0.8.10、dynweight 0.9.3、newapi 0.3.2、sub2api 0.3.2）

- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.28-20261224T091314Z.dump`（234,181,916 字节，0600，`pg_restore --list` 819 行 / `TABLE DATA` 117 条，sha256 `c8bea07b208d766335c2a0bd2e8b4a601117359b6ec86cd6f181f90ba5b391c8`）。
- 切换与核验（北京时间 17:27–17:31）：预检 `primary-first-v1` 零阻断（revision 78 → 80）；计划 `eac6e6d45d7013a18c3bb7c19063c520` `17:29:01.9–17:29:17.4`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`17:29:09.5–17:29:17.0` 本机 / `17:29:16.9` 公网）。切换后网关 0.1.141、核心 **0.3.28**，内置同步（rollout `#90`、`#91`）自动将 `anthropic` 升至 **0.6.4**（`^4.6`）、`codex` 升至 **0.8.10**，7 个启用插件全部 `active`、`restarts: 0`（anthropic 0.6.4、codex 0.8.10、gemini 0.6.2、grok_build 0.3.3、modelcheck 0.3.7、moderation 0.16.3、openai 0.7.3），5 个 install-only 插件保持 `installed`（`dynweight 0.9.3`、`newapi 0.3.2`、`sub2api 0.3.2` 已同步登记）；存量 73 条非空额度窗口、账号状态分布与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`），`AUTHURL-ORDER-OK`；分组 1 `gpt-6.3-astra` 临时密钥（`#111`，已删 `204`）双入口流式与非流式 `/v1/responses` 4 次全部 `200`、`billed`（`codex@0.8.10`，账本 `#1932175`–`#1932178` 链式闭合），`5xx = 0`、`429 = 0`、`401 = 0`，新增事件死信 0 条、`audit_logs` 后台 `plugin.account_request` 刷屏 0 条，日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0328/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.28/`。
- 回退：无迁移；因 `anthropic 0.6.4` 声明 `hostCompat: >=0.3.28 <0.4.0`（`codex 0.8.10` 兼容 `0.3.26`，`dynweight`/`newapi`/`sub2api` 未启用），如需退回 `0.3.26`，先按 CONTRACTS §176.4 清理可能保存的 `count_tokens` 账号设置键并经 `POST /api/v1/plugins/anthropic/upgrade {"version":"0.6.2"}` 将 `anthropic` 降回 `0.6.2`，再用 `0.3.26` 清单 `c271079633d78a4523a17a6bdd383308dfa7693f03ab94387dd2948b752d1fc1` 建 `primary-first-v1` 反向计划。

## 2026-12-23 核心 0.3.26（无迁移，primary-first-v1，本机构建；跨节点先来先得并发排队、大分组节点内共享限流与冷却读取、同号重试无位置按策略换号及原生 WebSocket 准入 503 对齐）

- 代码：`develop` `d2e32b1ef0`（PR #103 合并提交，与 server 集群同一提交），worktree `ec2pool:/opt/sup2api-gw/src0326`、`stage/own-0.3.26/`；`bin/sub2api` `42cc2358b1f0802959e913315dc88abbd8b2099d409eba52eb5dc772d533bc19`、`bin/sub2api-plugin` `83dd05cde7b1b4a53500667fe35ae5b05d71e92ebfb4b578858a0d980b5332a0`（均与 server 逐字节一致）；11 个未变内置包自 `own-0.3.25`、`codex-0.8.8.s2plugin`（`0f85bceabd98d16fc90aeb3de822f867e25b930896aef38eb27508c3f5365398`）自 `stage/codex-0.8.8` 逐字节复用（`COMPARE-OK`，均由 `sup2api-ec2pool-2026` 签名并通过 `trust.pub` `2214b9b9…03ad` 校验），17 个第一方插件 `HOST-VALIDATE-OK`。清单 **`c271079633d78a4523a17a6bdd383308dfa7693f03ab94387dd2948b752d1fc1`**（release `core-v0.3.26`，bundle `79ea7996cb3e940c42e116a860e88d4b754d5c6931971c5b3d0d2f9d3ac4d322`），strategy rolling，schema `f94f2c7216fdfa85ac68fbd509ec39cf632e18d41e2a3f6fbb19d4e567d32c64`（迁移 138 条）不变。
- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.26-20261223T143947Z.dump`（233,616,802 字节，0600，`pg_restore --list` 819 条 / `TABLE DATA` 117 条，sha256 `cbfc15841ffdfa19ab72cf35ec8388eff6b1f8e05f53cd90a07490a737a4f157`）。
- 切换与核验（北京时间 22:40–22:44）：预检 `primary-first-v1` 零阻断（revision 76 → 78）；计划 `912b5d03da9fbfbf7ed203250b6b4cf7` `22:42:03.0–22:42:18.0`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.5 秒**（`22:42:10.0–22:42:17.6` 本机 / `22:42:17.5` 公网）。切换后网关 0.1.141、核心 **0.3.26**，7 个启用插件全部 `active`、`restarts: 0`（anthropic 0.6.2、codex 0.8.8、gemini 0.6.2、grok_build 0.3.3、modelcheck 0.3.7、moderation 0.16.3、openai 0.7.3），5 个 install-only 插件保持 `installed`；存量 72 条非空额度窗口、账号状态分布与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`）；分组 1 `gpt-6.3-astra` 临时密钥（`#110`，已删 `204`）双入口流式与非流式 `/v1/responses` 4 次及随后 12 次真实请求全部 `200`、`billed`，新增事件死信 0 条、`audit_logs` 后台 `plugin.account_request` 刷屏 0 条，日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0326/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.26/`。
- 回退：无迁移，可用 `0.3.25` 清单 `c186df2a8fc97850b66d7b5b78ac8740b2b3f9f585940cd3cacdb4f136c8b754` 建 `primary-first-v1` 反向计划（已装 `codex 0.8.8` 保持不变）。

## 2026-12-22 核心 0.3.25 与 codex 0.8.7（迁移 0138，primary-first-v1，本机构建；刷新令牌保留额度窗口、检测/测试/刷新用量遇 401 自动刷新重试、codex 套餐与重置次数永久缓存及存量凭证自动补读）

- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.25-20261222T082824Z.dump`（226,751,364 字节，0600，`pg_restore --list` 813 条 / `TABLE DATA` 117 条，sha256 `c5fe3ba45837355e573fa54edd4c83b653a86bf196b2e3bbe58054091fddb5fd`）。
- 切换与核验（北京时间 16:28–16:31）：预检 `primary-first-v1` 零阻断（expected_revision 74）；计划 `0d7b4eb0f18450665d2a3cbb39fe30ee` `16:29:14.6–16:29:29.1`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`16:29:21.6–16:29:29.2`）。切换后网关 0.1.141、核心 **0.3.25**，`schema_migrations` 138 条且 `invalidate_account_quota_identity()` 触发器函数已更新；内置同步（rollout `#88`）将 `codex` 自 `0.8.6`（同日先行热升级 rollout `#87`）升至 **0.8.7**，7 个启用插件全部 `active`、`restarts: 0`，5 个 install-only 插件保持 `installed`；存量 70 条非空额度窗口、账号状态分布与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`）；`POST /api/v1/p/codex/subscription/summary` 与 `POST /api/v1/p/codex/reset-credits/summary` 返回 `200`；切换后承载 106 次真实流量（105 次 `200`、5xx `0`），`audit_logs` 后台 `plugin.account_request` 刷屏 0 条，新增事件死信 0 条，日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0325/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.25/`。
- 回退：已执行核心迁移 `0138`，网关预检拒绝跨 schema 直接回退到 `0.3.24`，优先修复前进；如需单退插件可执行 `POST /api/v1/plugins/codex/upgrade {"version":"0.8.6"}`（零停机）；整体回退须停 `sup2api-gw-a`、用上述 `sup2api-pre-0.3.25-20261222T082824Z.dump` 恢复数据库后 `redeploy` 回 `0.3.24` 清单 `e0ea44a88c8aae400dbdc736a349ee48a6d7524e5823d338b9ebd989682fda87`（丢备份后数据，未演练）。

## 2026-12-21 核心 0.3.24（自 0.3.22 跨版本升级，无核心迁移，primary-first-v1，本机构建；UI SDK 4.4.0/4.5.0、全量表格 URL 化、单账号交互式检测弹窗 `ModelCheckModal`、modelcheck 0.3.7、moderation 0.16.3、dynweight 0.9.2，保留线上 codex 0.8.3）

- 代码：`main`/`develop` `365e62c649`（与 server 集群同一提交），worktree `ec2pool:/opt/sup2api-gw/src0324`、`stage/own-0.3.24/`；`bin/sub2api` `03869d3e312ead1906274739c5306ff60580943493f9b771b9e2e96c730966c0`、`bin/sub2api-plugin` `26c58cb107dcdf8fa441c537890814fbf2ec6e7326aba07140fb4d0b31db5528`（均与 server 逐字节一致）；8 个未变内置包自 `own-0.3.22`、`codex-0.8.3.s2plugin`（`4585b1e5…`）自 `stage/codex-0.8.3` 逐字节复用，新打包 `modelcheck-0.3.7.s2plugin`（`2ceb4bf93d2b2881a7c3373834979a4fb12f5277a7ca51914ac31b1701a79304`，内容摘要 `1ed835d5f499937748c1dd8241a4c80449ad6e4107b98fe47822dd310c103f48` 与 server 一致）、`dynweight-0.9.2.s2plugin`（`7ee70a153cdecd440f54f8425f6a8983e2dc62431ca0821c5d0c88ced96be90b`）、`moderation-0.16.3.s2plugin`（`6ddbebb82c194f096cb6d0688bedba5dc9fc5e5fe591bd45949d5099080d9663`），均由 `sup2api-ec2pool-2026` 签名（`trust.pub` `2214b9b9…03ad`）；24 个插件二进制均嵌 `x/net v0.64.0`，17 个第一方包离线 `HOST-VALIDATE-OK`（`HostVersion = "0.3.24"`）。清单 **`e0ea44a88c8aae400dbdc736a349ee48a6d7524e5823d338b9ebd989682fda87`**（bundle `03a46576445237ff4424ec990a08954a959e10ed5da3fcf155651e0c04a6e2dd`），strategy rolling，schema `71bd11c3…ed240d`（迁移 137 条）不变。
- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.24-20261221T134716Z.dump`（223,054,643 字节，0600，`pg_restore --list` 805 条 / `TABLE DATA` 116 条，sha256 `de4bef2c23d093dfc213a88779bddb0ea3209742b421e0e84586504325d46018`）。
- 切换与核验（北京时间 21:47–21:49）：预检 `primary-first-v1` 零阻断（revision 72 → 74）；计划 `78e88bd7d1924af342ebf61ba2f0cc2a` `21:48:06.7–21:48:22.2`，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`21:48:14.3–21:48:21.9` 本机 / `21:48:22.1` 公网）。切换后网关 0.1.141、核心 **0.3.24**，内置同步自动执行 `modelcheck` 插件迁移 `0005_probes.sql` 并将已启用插件升至当前版本（anthropic 0.6.2、**codex 0.8.3**、gemini 0.6.2、grok_build 0.3.3、**modelcheck 0.3.7**、**moderation 0.16.3**、openai 0.7.3 全部 `active`、`restarts: 0`），5 个 install-only 插件保持 `installed`（含 `dynweight 0.9.2`）；`/api/v1/ui/plugins` 返回 `modelcheck 0.3.7`（`^4.5`）与 `moderation 0.16.3`（`^4.4`）；存量账号状态与系统设置前后逐字节一致（`DB-INVARIANTS-IDENTICAL`）；日志 `ERROR 0`、`panic 0`。记录 `10.60.1.7:/opt/sup2api-gw/rel0324/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.24/`。
- 回退：`modelcheck 0.3.7`、`moderation 0.16.3`、`dynweight 0.9.2` 的 `hostCompat` 分别为 `>=0.3.24 <0.4.0` 与 `>=0.3.23 <0.4.0`；如需回退核心至 `0.3.22`，需先经 `POST /api/v1/plugins/<key>/upgrade` 将 `modelcheck` 降回 `0.3.5`、`moderation` 降回 `0.16.2`（`0005_probes.sql` 新增的 `plg_modelcheck__probes` 表向后兼容无需删除），再用 0.3.22 清单 `2851aa55bac2f1396f6c211ea1c6e7d3e84bb40cd64c02c03daf780983b5db18` 建 `primary-first-v1` 反向计划。

## 2026-12-20 核心 0.3.22（无迁移，primary-first-v1，本机构建；新建账号切换认证方式保留基本信息、代理部分掩码密码展示与查看复制）

- 代码：`ec69f5db3`（与 server 集群同一提交），worktree `ec2pool:/opt/sup2api-gw/src0322`、`stage/own-0.3.22/`；`bin/sub2api` `0d71fd3159b75fb6ff054404d87f06f21398182c3ba123fce9c687625e559a09`、`bin/sub2api-plugin` `d104c9da79afc7a1dbdf09da48689461a7e652b917a171ca55657370bb5db237`（均与 server 逐字节一致）；12 个内置插件包全部逐字节复用线上已签名原包（10 个自 `own-0.3.21` + `codex-0.8.2` `98fe7496…` + `modelcheck-0.3.5` `49c9cbb9…`，密钥 `sup2api-ec2pool-2026`，`trust.pub` `2214b9b9…03ad`），17 个第一方包离线 `HOST-VALIDATE-OK`（`HostVersion = "0.3.22"`）。清单 **`2851aa55bac2f1396f6c211ea1c6e7d3e84bb40cd64c02c03daf780983b5db18`**（bundle `a5b446da57f9920db8da1515b83f445fc55f6281c48068d856118b0872ec05aa`），strategy rolling，schema `71bd11c3…ed240d`（迁移 137 条）不变。
- 升级前备份（`10.60.1.7:/opt/sup2api-gw/`）：`backups/sup2api-pre-0.3.22-20261219T194104Z.dump`（213,308,443 字节，0600，`pg_restore --list` 805 条 / `TABLE DATA` 116 条，sha256 `13eeb65180b5c462db2afc15f4cfd6589e6644625acb023c084f97ad62b38291`）。
- 切换与核验（北京时间 03:41–03:47）：预检 primary-first-v1 零阻断（revision 70 → 72）；计划 `9281998973f7836bf214bf632f0db6b9` 03:41:51.5–03:42:06.0，本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io` `/readyz` 停服窗口约 **7.6 秒**（`03:41:58.2–03:42:05.9`）。切换后网关 0.1.141、核心 **0.3.22**，7 个启用插件全部 `active`（anthropic 0.6.2、codex 0.8.2、gemini 0.6.2、grok_build 0.3.3、modelcheck 0.3.5、moderation 0.16.2、openai 0.7.3），5 个 install-only 插件保持 `installed`；存量账号状态（6 个 `active`、25 个 `auto_disabled`、57 个 `disabled`）与 `settings`（`failure_policy`、`scheduling`）前后逐字节一致（`DB-STATE-IDENTICAL`）；日志 `ERROR 0`、`panic 0`；`GET /api/v1/proxies` 与 `GET /api/v1/lookup/proxies`（含 `#176`）实测返回 `password_masked` 与部分掩码 `protocol://user:masked@host:port` 摘要且不含“无认证”占位。记录 `10.60.1.7:/opt/sup2api-gw/rel0322/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.22/`。
- 回退：无迁移，可用 0.3.21 清单 `53fcf56b58212e80578a9c1bbf1622c9a18caeee459594f6c300495161c7871b` 建 `primary-first-v1` 反向计划（插件 `codex 0.8.2`、`modelcheck 0.3.5` `hostCompat` 兼容 0.3.21，保持新版本不变）。

## 2026-12-19 modelcheck 0.3.5 零停机在线热升级与样本不足账号补发/部分匹配重测

- 代码：`dbe0ef33d`；在 `ec2pool`（`/opt/sup2api-gw/stage/modelcheck-0.3.5/`）构建 `modelcheck-0.3.5.s2plugin`（sha256 `49c9cbb9df9fb96517855d08aeb350b6b625bf2f39bddf575dd77ca5da9542c5`，`bin/plugin` amd64 `8cae23d9e1d08d59dce2523b470e80df2f2320af1966a5f6a1f1a35ee899cd72` / arm64 `e7695cec1dbaf20117ec61334c0bcf0d18f4f7ae4db44356a552fa53bbc2cc0f`，嵌 `x/net v0.64.0`，由 `sup2api-ec2pool-2026` 签名并通过 `trust.pub` `2214b9b9…` 与 12 个内置包离线 `HOST-VALIDATE-OK` 校验）。
- 热升级与重测实证（北京时间 23:40–23:55）：传至 `10.60.1.7:/opt/sup2api-gw/rel0321/modelcheck-0.3.5.s2plugin`，经管理 API 上传审批并执行 `POST /api/v1/plugins/modelcheck/upgrade {"version":"0.3.5"}`（rollout #81），`node-a` 核心 0.3.21 零停机热切换至 **modelcheck 0.3.5**（`state: active`、`restarts: 0`、`ERROR: 0`、本机 `18080` 与公网 `https://sup2api.32.191.20.99.sslip.io/readyz` 均为 `200`）；对原 `0.3.4` 下处于 `insufficient` 的 14 个在线账号重测 `gpt-6.3-astra`，其中 12 个经并发补发凑满 `3/3` 有效样本校准判定 `mismatched`（`gpt-5.6-luna` `99.9%–100.0%`），2 个（`#59`、`#94`）补发后以 `2/3` 部分匹配判定 `mismatched`（`gpt-5.6-luna`），连同首轮 9 个 `mismatched` 账号共 23 个降智账号已全部停用，保留 3 个 `matched` 账号（`#61`、`#65`、`#69`）在线调度。

## 2026-12-19 核心 0.3.21（自 0.3.13 跨版本升级，迁移 0135–0137，primary-first-v1、modelcheck 0.3.4、站点配置与 `x/net` v0.64.0 全套内置包）

- 升级前预检与备份（`10.60.1.7:/opt/sup2api-gw/`）：`request_precharges` 0 行，`schema_migrations` 134 条；在线备份 `backups/sup2api-pre-0.3.21-20261219T055111Z.dump`（206 MB，`pg_restore --list` 789 条 / `TABLE DATA` 115 条，sha256 `881936e84524ae553fa4cbe297746db42eda6e6781845daffb6c0d20d226b5ce`）。
- 切换（北京时间）：预检 primary-first-v1、blockers 为空（revision 68）；计划 `850b18aff74d24ad6c779cb140c3516c` 14:01:38–14:01:54，停机迁移窗口 `14:01:46.2–14:01:54.3`（本机 `18080` 约 **8.1 秒**，公网 `https://sup2api.32.191.20.99.sslip.io` 约 **8.2 秒**）。随后内置 rollout（#75–#78）将 7 个已启用插件自动批准升至当前版本（`bundled plugins run the versions of this release`）。
- 核验：网关 0.1.141、核心 0.3.21，`schema_migrations` 137 条，`request_precharges` 已删除，Valkey 无 `billing:breaker`；7 个启用插件 active（anthropic 0.6.2、**codex 0.8.0**、gemini 0.6.2、grok_build 0.3.3、**modelcheck 0.3.4**、**moderation 0.16.2**、**openai 0.7.3**），5 个 install-only 插件保持 `installed` 未启用；失败策略与 codex 设置与升级前一致，`GET /api/v1/site` 200；日志 ERROR 0、panic 0。线上 85 个非删除 codex 账号在升级前（12-18 17:05 UTC 起）均处于 `auto_disabled`（24）或 `disabled`（61），未改动任何存量账号状态，临时测试密钥（103）已删。记录 `10.60.1.7:/opt/sup2api-gw/rel0321/`、`ec2pool:/opt/sup2api-gw/stage/own-0.3.21/`。
- 回退：已执行单向迁移 0135–0137，网关预检会拒绝跨 schema 反向计划，优先修复前进；极端情况下只能停 `sup2api-gw-a`、用上述 `sup2api-pre-0.3.21-20261219T055111Z.dump` 恢复数据库后 `redeploy` 回 0.3.13 清单 `f5c6058002510f7d4cb2b54efba7f8ce4eaa0eb54a8af571a16bde246c9b8ce3`（丢备份后数据，未演练）。

## 2026-12-16 核心 0.3.13（无迁移，primary-first，本机构建；modelcheck 0.2.0、内置 codex 换成线上 0.7.6 原包）

- 同一提交 `f55c5de80`（与 server 集群相同代码），worktree `src0313`，`stage/own-0.3.13/`，密钥 `sup2api-ec2pool-2026`（不能用 server 的清单：trust.pub 不同）。清单 `f5c6058002510f7d4cb2b54efba7f8ce4eaa0eb54a8af571a16bde246c9b8ce3`；`bin/sub2api` `d823cef2…1f02` 与 server 一致；除 modelcheck-0.2.0 外内置包复用本机原包（codex-0.7.6 `a5b627aa…` 取自 `stage/codex-0.7.6`）。
- 备份 `backups/sup2api-pre-0.3.13-20261216T025557Z.dump`（sha256 `a2318a9b…a030d3c5`）。预检 primary-first-v1（revision 66 → 68），计划 `43d3a5c11da5b0c888772c15870a1619`，本机 `18080` 停服约 4.0 秒（10:56:38.2–10:56:42.2 北京），公网 sslip 4.2 秒。
- 核验：6 个启用插件 active，modelcheck 0.2.0 预装未启用；ERROR 0；失败策略、#37 PG 内存参数、codex 设置前后一致；codex HTTP 6/6 与原生 WS 两轮冒烟通过、计费正常。观察 20 分钟成功率 98.97%（升级前 99.34%），overloaded 0。记录 `rel0313/`，详见 CHANGELOG 2026-12-16 一节。
- 回退：用 0.3.12 清单 `791d897f4fb5b7192484d2ad18c2faf49ba03be9097421b4386aa4ad89865a4b` 建 primary-first-v1 反向计划（插件只升不降）。

## 2026-12-15 核心 0.3.12（moderation 0.16.1，primary-first 约 4 秒；详见 CHANGELOG 2026-12-15 一节）

## 2026-12-14 核心 0.3.11（迁移 0134，primary-first，本机构建；计费去热点与新增内置插件 modelcheck 0.1.0）

- `develop` `9f6efbfb1`，清单 `7405d9cb2b09507bb995ce932baad2346fc83f0c615839492d7bfe31b31e8f31`（bundle `79a177c237b9390f2a70d2ee2ead04eda141276610fa7d473ed9480eae3efa3c`）；`bin/sub2api` 与 server 逐字节一致（`9f5aee70…8f02`），10 个未变内置包复用已签名原包，新构建 `modelcheck 0.1.0`（install-only）与 `codex 0.7.4`（线上保持 `codex 0.7.6`）。升级前核心 0.3.8（revision 62）。发布前 pg_dump 到 `backups/sup2api-pre-0.3.11-20261213T195502Z.dump`（190,120,496 字节，sha256 `e195a700…e906b`）。
- 预检 primary-first-v1（revision 62 → 64），计划 `38ea517778991a3099b78b97e9ba3ca9`，本机 `18080` 停服约 4.2 秒（03:55:47.3–03:55:51.5 北京），公网 `sslip` 4.4 秒。迁移到 134；6 个启用插件 active（`codex 0.7.6`、`openai 0.7.2` 等），restarts 0，`modelcheck 0.1.0` installed（未启用），ERROR 0、panic 0；失败策略（revision 7）、codex、审核、账号协议设置前后逐字节一致，#37 的 PG 内存参数未变、`sup2api-pg-1` 未重建。HTTP 6 项与双轮原生 WebSocket 冒烟（`WS-SMOKE OK`）全部 200 billed，零预扣、零 `503 billing is busy`，13 条新流水链式闭合；临时密钥已删。
- 回退：迁移 0134 后预检拒绝直接回退，首选修复前进；其余做法见 CHANGELOG 2026-12-14 一节。

## 2026-12-10 核心 0.3.8（无迁移，primary-first，本机构建）

- `main` `1b3b88966`，`src038`，`stage/own-0.3.8/`，清单 `8f84e60ca7ca32c2f4cb87a44322f3a8452bc1127f4f970bf5f8d9226e40e445`（bundle `a4d09ada…ad60a`）；除 codex 0.7.3 外 10 个内置包复用 0.3.7 已签名原包。发布前 pg_dump 到 `backups/sup2api-pre-0.3.8-20261210T052345Z.dump`（sha256 `828aaa0c…0f388`）。
- 预检 primary-first-v1（revision 60 → 62），计划 `d9b62b33bd5a984fb065aa6739d7c922`，停服约 4.0 秒（13:25:22.8–13:25:26.8 北京）。6 个启用插件 active（`codex 0.7.3`），restarts 0，ERROR 0、panic 0；HTTP 与双轮原生 WebSocket 冒烟（`WS-SMOKE OK`）全部 200 billed，核验记录在 `/opt/sup2api-gw/rel038/` 与 CHANGELOG 2026-12-10 一节。

## 2026-12-07 核心 0.3.3（无迁移，primary-first，本机构建；socks5 代理下的原生 WS 修好）

- develop `918400798`，`src033`，`stage/own-0.3.3/`，清单 `bf0b6481…244c`；除 codex 0.6.1 外内置包复用 0.3.2 的。发布前 pg_dump 到 `backups/sup2api-pre-0.3.3-20261206T194102Z.dump`。
- 预检 primary-first-v1，停服约 4.0 秒（03:46:42.7–03:46:46.7 北京）。随后打开 codex `native_websocket`，原生 WS 冒烟 9 个 turn 里 8 个成功，另 1 个是上游 overloaded。核验、冒烟与回退方式见 CHANGELOG 和 `rel033/`。
- WS 出问题时执行 `rel033/codexws.py off`（或在管理台关掉“原生 WebSocket”），会话回到 HTTP 桥。

## 2026-12-07 核心 0.3.2（无迁移，primary-first，本机构建；codex 0.6.0 原生 Responses WebSocket）

- develop `197b003ba`，`src032`，`stage/own-0.3.2/`，清单 `3256b2af…0206`。发布前 pg_dump 到 `backups/sup2api-pre-0.3.2-20261206T184724Z.dump`。
- 预检 primary-first-v1，停服约 4.2 秒（02:53:37.6–02:53:41.8 北京）。带流量发布，17 个在途流式请求记为 499，插件切换时另有 3 个流中断。
- 原生 WS 经 socks5 代理返回 502（SOCKS5 问候被拆段，0.3.3 修复），当时关掉了 `native_websocket`。codex 0.6.0 不兼容 0.3.1，不能走 primary-first 回退。

## 2026-12-06 核心 0.3.1（无迁移，primary-first，本机构建；协议卡入口选模型、JSON 统一结构）

- 用户原话“更新上去”。develop `3208c16d2`，`stage/own-0.3.1/`，清单 `c5772050…b6c6d`；内置插件包复用 0.3.0 的（哈希一致）。新 bundle 拷进 `publish/sup2api/` 后是 0600，执行前改为 0644。
- 预检 primary-first-v1，停服约 4 秒（17:31:51–17:31:55 北京），revision 48；核验与冒烟通过，见 CHANGELOG 与 `rel031/`。

## 2026-12-06 核心 0.3.0（迁移 0132，单向，停机重新部署，本机构建；一个协议多个端点、插件协议 4）

- 用户授权：用户先切走流量，再停机升级；按规则不备份。完整发布说明见 CHANGELOG 2026-12-06 一节，现场文件 `rel030/`（`RUNBOOK.md` 有逐步命令）。
- 发布前：网关 0.1.141、核心 0.2.0，revision 45；只装 11 个内置插件。源码 `src030`（develop `bc4ee7f5`），产物 `stage/own-0.3.0/`，清单 `0c4d01f4…2db4`，maintenance。
- 窗口（UTC 06:59:28.8–07:00:13.2，停服 44.5 秒，正常启动再断 4.2 秒）：停 node-a → 等心跳过期 → `redeploy -digest 0c4d01f4…` → `serve -bootstrap`（0132）→ 去掉 override。primary-first 会被旧插件 hostCompat 拦下，插件协议升级只能这样做。
- 核验：revision 46，迁移 132 条，旧 id 0，统计 diff 为空，6 个启用插件新版本 active，ERROR 0；responses、chat 冒烟 200 billed。
- 回退：0132 单向、无本次备份，只能修复前进。

> 0.2.0（2026-12-05，revision 45）的记录见 CHANGELOG 2026-12-05 一节与 `rel020/`。

## 2026-12-02 网关 0.1.140 + 核心 0.1.325（迁移 0127，primary-first，本机构建；PR #10 插件分平台、codex 0.3.2）

- 用户授权：先升网关，再升核心，只动 ec2pool（讨论串 #12）。准备与评估见共享文件 `thread12/pre-deploy.md`，完整发布说明见 CHANGELOG 2026-12-02 一节。
- 发布前（只读，`rel325/check-before.out`）：网关 0.1.139（二进制 `c02f39bf…9870`）、核心 0.1.324（清单 `1bdd068a…609e`），revision 40，6 个启用插件 active、restarts 0；`updater.releases` 没有 0.1.325。09:33 UTC 以后没有真实流量。
- **备份**：`rel305/backup.sh pre-0.1.325` → `backups/sup2api-pre-0.1.325-20261201T171734Z.dump`（72,511,134 字节，0600，9 秒，`pg_restore --list` 757 项，sha256 `716d3d0b…db45`，`rel325/backup.out`）。
- 源码：`src325`（`git -C src324 worktree add --detach`，develop `35d74e90c`）。
- **网关**：`stage/own-gateway-0.1.140/`，`docker build -f deploy/gateway/Dockerfile --build-arg VERSION=0.1.140`（8 秒），镜像 `sha256:0c5ba9e0…ab75`，二进制 `6fa9a10b810973ee55aa01be8cda73b223ae438e81cc34a3b67f4c3b2545eaff`。`rel325/gwswap.sh`：在途 0 → `.env` 备份 `.env.bak-gw139` → `GATEWAY_IMAGE=sup2api-gateway:0.1.140` → `docker compose up -d --no-deps node-a`（17:18:23.8 UTC）；`/readyz` 17:18:23.96→17:18:28.97 不可用约 5 秒（`gw-probe.log`）。核验（`check-after-gw.out`）：网关 0.1.140、核心 0.1.324，插件正常，ERROR 0。
- **核心**：`stage/own-0.1.325/`（`env.sh`：`SCHEMA` `8af1656d…ef8b`、`LAST_MIGRATION=0127_plugin_version_artifacts.sql`；`pack.sh`：strategy 断言 maintenance、`codex-0.3.2.s2plugin`），构建 203 秒、打包 `PACK-OK`；清单 `c9f3fa72db7badd3a43126307556ce9d32b83bf8c8f1cdedd2faf1812e681f16`（amd64 `a2e787e0…d6ff`），maintenance。17:32:17 import；`observe.py`（要 `sudo`，读 `shell.token`）预检 primary-first-v1、无阻断、expected_revision 40；计划 `bca9e678a801504095f90183af7bfb03` 17:32:31.4→17:32:40.6，0127 于 17:32:39.1 应用；**停服** 本机与公网 sslip `/readyz` 503 17:32:36.5→17:32:40.5 约 4 秒；revision 42。
- 核验（`check-after.out`、`smoke.out`）：核心 0.1.325、网关 0.1.140；anthropic 0.4.0、codex **0.3.2**、gemini 0.4.1、grok_build 0.1.1、moderation 0.13.2、openai 0.5.0 active、restarts 0，5 个 install-only 不变；内置同步 17:32:46 升级 codex，另 10 条同版本内置包 WARN（正常）；ERROR 0、panic 0；`plugin_versions.artifacts` 存在。临时密钥 gpt-6-astra 的 `/v1/responses`、`/v1/chat/completions` 非流式与流式 200、`billed`（codex@0.3.2；输入 token 由 0.1.324 的 13 变为 89，即注入块），`/v1/messages` 404（分组没有 Anthropic 协议绑定，0.1.318 起如此），密钥已删。
- 回退：网关换回 `.env.bak-gw139` 重建 node-a；核心不能用反向计划回 0.1.324，只能停机撤销 0127（删列与 `schema_migrations` 行，或恢复上面的备份）后 `redeploy -digest 1bdd068a…` + `serve -bootstrap`，步骤见 CHANGELOG。

## 2026-12-01 核心 0.1.324（无迁移，本机构建；moderation 0.13.2、账号类型筛选；0.1.323 作废）

- 0.1.323 作废（北京时间 14:34–14:40，清单 `66d852b5…c91d`）：构建时设了 `PLATFORMS=linux/amd64`，插件包缺 arm64 二进制，内置同步报 44 条 `plugin manifest validation failed`；14:40:21 用 0.1.322 清单 `3576de72…5004` primary-first 回退，约 5 秒。
- 升级（北京时间 14:50，从 0.1.322）：14:48:54 import 清单 `1bdd068ac876cec53aec237878e7e74922ccbdb9c477b3c56d848a3f20d4609e`（amd64 `6e0b0535…b529`），预检 primary-first-v1、expected_revision 38、无阻断；计划 `298e9980a52395de3c881bb379bab8aa` 14:50:06.7→14:50:15.3，`/readyz` 503 约 4.1 秒。网关仍 0.1.139。
- 核验：6 个启用插件 active、restarts 0；内置同步 14:50:23 把 moderation 0.13.1 升到 0.13.2；55 分钟内 ERROR 0、panic 0；gpt-6-astra `/v1/responses` 非流式与流式 200、`billed`；`GET /accounts/type-counts` 200（74 个账号）；审核器配置前后一致。成功率（UTC）：升级前 05:40–06:35 91.5%（749 个），升级后 06:50–07:45 96.1%（616 个），上游 `item_fake_ttft_…` 400 由 54 降为 0。
- 回退：用 0.1.322 清单 `3576de72…5004` 建 primary-first-v1 计划。记录在 `/opt/sup2api-gw/rel324/`（0.1.323 在 `rel323/`），详见 CHANGELOG 0.1.324 一节。

## 2026-11-30 核心 0.1.322（无迁移，本机构建；内置 codex 0.3.1、grok_build 0.1.1、新建预生成 ID、移除 grok_apikey）

- 升级（`rel322/`，北京时间）：18:28:11 import，预检 primary-first-v1、只有 node-a、无阻断（expected_revision 32，在途请求 0），计划 `56f936e5d42d1f2d5ca535615bd2320b` 18:28:37.9→18:28:47.1；`/readyz`（本机 18080 与公网 sslip）503 18:28:42.9→18:28:47.0 约 4.1 秒。
- 回滚：无迁移，可用 0.1.321 清单 `7819a961…a133` 建计划（插件只升不降）。

## 2026-11-30 核心 0.1.321（无迁移，本机构建；内置 codex 0.3.0、grok_build 0.1.0、moderation 0.13.1，一等 socks5h）

- 用户要求对齐 `touwaeriol/sup2api` 与 `Sub2API-Devs/sup2api` 的 `develop`（双父节点合并提交 `1ae824e0a`）并部署到 ec2pool。
- 升级（`rel321/`，北京时间）：16:13:57 import，预检 primary-first-v1、只有 node-a、无阻断（expected_revision 30，在途请求 0），计划 `5b6e30e0743e45110b5f610735decc64` 16:14:35.4→16:14:44.6；`/readyz`（本机 18080 与公网 sslip）503 16:14:40.4→16:14:44.4 约 4 秒。
- 回滚：无迁移，可用 0.1.320 清单 `b0cd7367…3995` 建计划（插件只升不降；codex 0.3.0 与 grok_build 0.1.0 要求核心 >=0.1.321，若回退核心需先停用这两个插件）。

## 2026-11-30 核心 0.1.320（无迁移，本机构建；0.1.319 跳过）

- 用户同意把 develop `4bfdb952c`（PR #2 合并提交）依次发到 ovh 和 ec2pool。0.1.319 只发到了 ovh，这里从 0.1.318 直接升到 0.1.320。
- 构建：`src320`（`git -C src318 worktree add`，develop `4bfdb952c`，与 ovh 0.1.320 同一提交），`stage/own-0.1.320/`（照 own-0.1.318 的 rolling 脚本，`LIVE_SCHEMA` = `SCHEMA` = `f8252885…5531`，密钥 `sup2api-ec2pool-2026`，`PREV_TRUST_SHA256` `2214b9b9…03ad`），167 秒；清单 `b0cd73674ee5661e102b320a35c829735f77ede0b5021087341408ea9be23995`（amd64 `45e00e4b…45a4`、arm64 `14bad5a5…805a`），rolling。核心 amd64 `sub2api` `b32df2fd…da77` 与 ovh 逐字节相同；内置 codex 0.2.5（原 0.2.3），其余版本不变，同版本的包因 SDK 变化内容不同，节点保留已存的包（WARN `version already stored with other content`）。
- 升级（`rel320/`，北京时间）：01:02:04 import，预检 primary-first-v1（单节点，expected_revision 28），计划 `a63667f3af754944ed1a07b627353c76` 01:02:12.9→01:02:21.0；`/readyz` 503 01:02:17.8→01:02:20.9 约 3 秒。
- 核验：核心 0.1.320、网关 0.1.139；anthropic 0.4.0、codex 0.2.5、gemini 0.4.1、moderation 0.13.0、openai 0.5.0 active、restarts 0（`check-after.out`）；计划开始后日志 ERROR 0。**请求链路没有实测**：分组 chatGPT 的 73 个 codex 账号自 11-29 19:00 起全部 disabled、不可调度，usage_logs 最后一个请求在 11-28 09:41；`chatgpt_test.py` 11 个请求全部 503 `no_available_account`（`chatgpt-after.out`，临时密钥已删）。账号没有动。
- 回滚：无迁移，可用 0.1.318 清单 `12a0756d…d7dd` 建计划。

## 2026-11-28 核心 0.1.318（无迁移，本机构建）

- 用户 2026-11-27 18:41 UTC 原话“更新到ec2pool”。
- 构建：`src318`（`git -C src317 worktree add`，develop `268bdf448`，与 ovh 0.1.318 同一提交），`stage/own-0.1.318/`（照 own-0.1.316 的 rolling 脚本，`LIVE_SCHEMA` = `SCHEMA` = `f8252885…5531`），168 秒；清单 `12a0756d69f33f66f96d87d097de50fe11b7597fca26f7e017fe844ab633d7dd`（amd64 `b588ff40…0535`、arm64 `20695da3…ffd4`），rolling。核心 amd64 `sub2api` `12b41a9a…9e37` 与 ovh 逐字节相同，内置包与本机 0.1.317 相同。
- 升级（`rel318/`，北京时间）：02:45:45 import，预检 primary-first-v1（单节点，expected_revision 26），计划 `b32783b078ef5cf621e03d81fa5462ef` 02:45:48.6→02:45:55.1；`/readyz` 503 02:45:51.5→02:45:55.5 约 4 秒。
- 核验：核心 0.1.318、网关 0.1.139；5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py` 11 个请求全部 200、`billed`。`nomodel_test.py`（chatGPT 分组请求列表外的 gpt-4o-mini）：openai 格式 503 `no_available_account`「no account in this group serves this model」（0.1.317 是「no available account」），anthropic 格式仍 404（全部协议绑定）。
- 回滚：无迁移，可用 0.1.317 清单 `97a426cf…cd3e` 建计划。

## 2026-11-28 核心 0.1.317（迁移 0126，主节点优先，本机构建）

- 用户 2026-11-27 16:25 UTC 原话“更新上去”。
- 发布前（只读，`rel317/precheck.out`）：payment 插件没装（`plugins` 无该行，`plg_payment__*` 表都不存在），0126 手册第一节第 2、3 项不适用；没有另做数据库备份（用户规则）。
- 构建：`src317`（`git -C src316 worktree add`，develop `a6c57802c`，与 ovh 同一提交），`stage/own-0.1.317/`（env.sh 照 own-0.1.316，pack 断言 maintenance 照 own-0.1.314；`LIVE_SCHEMA` `d3f7a424…b927`、`SCHEMA` `f8252885…5531`，密钥 `sup2api-ec2pool-2026`，`PREV_TRUST_SHA256` `2214b9b9…03ad`），184 秒；清单 `97a426cfdd766334e3af54a67734a8988050bf20c16d8eb064df1eb53cffcd3e`（amd64 `e5bce6a8…fe96`、arm64 `617534a3…9825`），maintenance。核心二进制与 ovh 的构建逐字节相同，内置插件版本与线上相同。
- 升级（`rel317/`，北京时间）：00:30:46 import，预检 primary-first-v1、只有 node-a、无阻断（expected_revision 24），计划 `41ba1a40f002b086859500e1f4444194` 00:30:56.9→00:31:03.7，迁移 0126 于 00:31:02.6 应用。**停服**：`127.0.0.1:18080` 与公网 sslip `/readyz` 503 00:30:59.8→00:31:03.8 约 4 秒。
- 核验：核心 0.1.317、网关 0.1.139；5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py` 11 个请求全部 200、`billed`；六张新表都在，`promo_codes` 0、`redeem_codes` unused 0；`GET /api/v1/topup/settings` 200，菜单有“充值/支付”。key 1 自 11-27 13:35 起没有请求，升级前后成功率无从对照。
- 回滚：0126 只新建表，可用 0.1.316 清单 `93dafeb0…54bb` 建反向计划（没有 payment 插件，不涉及兑换码对账）。

## 2026-11-25 核心 0.1.316（无迁移，本机构建，codex 0.2.3）

- 用户 11:47 UTC 原话“合并 pr，更新服务”。
- 构建：`src316`（develop `83f734cb3`），`stage/own-0.1.316/`（照 own-0.1.315），162 秒；清单 `93dafeb00beeaa4a2a4927841baa8e93cd9d341de5bf950f20a8ece4980454bb`（amd64 `1185e9b2…b24b`、arm64 `86980084…cab3`），内置 codex 0.2.3 用 `sup2api-ec2pool-2026` 签名。
- 升级（`rel316/`，北京时间）：19:57:19 import，预检 primary-first-v1（expected_revision 22），计划 `385356769033597463fa127f22a335bf` 19:57:29.3→19:57:37.1；`/readyz` 503 19:57:34.3→19:57:37.3 约 3 秒。内置同步 19:57:42 把 codex 升到 0.2.3（rollout 23）。
- 核验：核心 0.1.316，5 个启用插件 active、restarts 0，日志无 ERROR；`chatgpt_test.py` 11 个请求全部 200、`billed`。
- 观察 19:57–20:10：key 1 的 `server_is_overloaded` 失败 7 个，客户端收到 529（使用记录 529），都没有换号，因为 19:58:07 超级管理员在控制台把故障策略改成 revision 2、`retry_enabled: false`（`settings.failure_policy`，旧版本在 `failure_policy_history`）。
- 回滚：无迁移，可用 0.1.315 清单 `ef85b6ef…f0ea` 建计划。

## 2026-11-25 核心 0.1.315（无迁移，本机构建）

- 用户 08:05 UTC 原话“同意发布 0.1.315 到 ovh 和 ec2pool”。
- 构建：`src315`（develop `22e17fd6f`），`stage/own-0.1.315/`（照 own-0.1.314，`LIVE_SCHEMA` = `SCHEMA` = `d3f7a424…b927`，pack 断言 rolling），167 秒；清单 `ef85b6efda27136a7c93ec5be4f488afd65a546302dfa8202162f45d568af0ea`（amd64 `a73ce738…c635`、arm64 `0fcc3f85…aab8`）。
- 升级（`rel315/`，北京时间）：16:10:53 import，预检 primary-first-v1（单节点，expected_revision 20），计划 `dda7e23bda61801c249ba3464f68a91c` 16:11:04.7→16:11:12.4；`/readyz` 503 16:11:09.6→16:11:12.6 约 3 秒。
- 核验：核心 0.1.315，5 个启用插件 active、restarts 0，日志无 ERROR；`evtypes.py` 8 个流式请求都成功，其中一个开头过载在账号 47 记 500、换到账号 63 成功并计费。上线后 16 分钟 key 1 流式 24 个全部成功（1 个开头过载换号成功），升级前一小时是 53 个里 16 个过载失败（CHANGELOG 0.1.315）。查询：`rel315/` 的 `check.sh`，开头过载的原始事件 `docker logs sup2api-gw-a 2>&1 | grep "stream error event"`。
- 回滚：无迁移，可用 0.1.314 清单 `38c993ee…0243` 建计划。

## 2026-11-25 核心 0.1.314（从 0.1.311，经过迁移 0125，主节点优先，本机构建）

- 用户 07:10 UTC 在卡片上选“ovh 滚动 + ec2pool 停机升级”，07:35 UTC 原话“同意发布 0.1.314 到 ovh 和 ec2pool”。
- 发布前（只读）：0125 手册第一节第 1 项两条都是 0 行；`market_sources` 只有 `id=1 local-dev`（`http://market:8080/index.json`，本地开发市场 `sup2api-market-1`），按演练结论不改名，接受 0125 删除；compose 的 `SUB2API_MARKET_SOURCES` 是 `""`、`SUB2API_DEV_MARKET_URL` 照旧，不用改 compose，不重建网关容器。没有另做数据库备份（用户规则）。
- 构建：`src314`（`git -C src311 worktree add`，develop `038a34977`），`stage/own-0.1.314/`（env.sh、build.sh、pack.sh 照 own-0.1.311，`LIVE_SCHEMA` `395364cf…2436`、`SCHEMA` `d3f7a424…b927`，密钥 `sup2api-ec2pool-2026`，`PREV_TRUST_SHA256` `2214b9b9…03ad`），165 秒；清单 `38c993ee64946ab6e7cde8660a03ee4815bc29dee76702517cf4c042d1270243`（amd64 `99e44c68…61b`、arm64 `6f109abc…f1c`），maintenance。核心二进制与 ovh 的构建逐字节相同。
- 升级（`rel314/`，北京时间）：清单与 bundle 放进 `publish/sup2api/`，15:37:19 `docker compose exec -T node-a sub2api-shell import …`；`observe.py` 预检 primary-first-v1、只有 node-a、无阻断（expected_revision 18）；计划 `0307b401bc327db2b4191aaa02d7643e` 15:37:32.3→15:37:40.1（prepare、maintenance、stop、start-primary 时迁移 0125、admit、local），revision 18→20。**停服**：`127.0.0.1:18080` 与公网 sslip `/readyz` 503 15:37:37.2→15:37:40.2 约 3 秒。
- 核验（`check.sh`、`chatgpt_test.py`、`evtypes.py`）：核心 0.1.314、网关 0.1.139；anthropic 0.4.0、codex 0.2.2、gemini 0.4.1、moderation 0.13.0、openai 0.5.0 active、restarts 0；商店是官方商店的 `6 正式 main 默认`、`5 测试 develop`；日志无 ERROR（WARN 只有 Landlock、验签关闭、内置包同版本不同内容这些已知项）；临时密钥（已删）chat、responses 非流式与流式都返回 200。`evtypes.py`（只打印事件名和时间）抓到过载流的真实顺序与错误对象（CHANGELOG 0.1.314），据此在 `a3b1dfdc5` 修正了扣住的判定，0.1.314 上开头的过载仍是 `response_committed`。
- 回滚：经过 0125，只能恢复备份（没有另做），不回退，修复前进。

## 2026-11-21 核心 0.1.305 + 网关 0.1.139（停机重新部署，本机构建，先备份）

- 发布前（只读，`psql305.sh`、`rel305/`）：网关 0.1.138、核心 0.1.303，无在途计划；PostgreSQL 16.16，库 310 MB，核心用户 `sup2api` 是超级用户兼属主，权限四项为真；旧角色与 schema 只有 `plg_anthropic`、`plg_moderation`（无会话）；全部插件内置，volcengine 只安装、无账号无任务；近 30 天跨平台转换 0 行（`rel305/conversions-before-upgrade.csv` 只有表头；`/v1/chat/completions` 打到 codex 账号是同平台适配）；近 7 天用到的 9 个模型都有价格；没有分组设过请求体上限。分组 `chatGPT` 73 个 codex 账号，最近一小时 178 个请求，成功率约 83%（失败都是上游错误）。升级前用 `rel305/chatgpt_test.py` 跑了一遍基线（`chatgpt-before.out`）。
- 构建（`stage/own-0.1.305/` 的 `env.sh`、`build.sh`、`pack.sh`，与 ovh 的 0.1.305 同一套做法）：`src305` 克隆 touwaeriol/sup2api，检出 develop `375f829a7`；`build-ui.sh` 45 秒，`build-go.sh`（amd64 全量加模型检查、arm64 两个二进制）与发布工具共 160 秒；`package-core.sh` 用本机新生成的密钥 `sup2api-ec2pool-2026` 签内置包（`PREV_TRUST_SHA256` 留空：这里换了密钥）。清单 `8054723a5c1b35fd01f40d78a5429a403c544faf9fe29512364bb89117e0e5bd`（amd64 bundle `67755dea…e1ae`、arm64 `06c33b27…5a19`），`schema_before` `19cabc85…c100`、`schema_after` `6c0c081d…ae59`，strategy maintenance。`bin/sub2api`（`f11e0bd6…ad8c`）、`bin/sub2api-plugin` 与 ovh 上的构建逐字节相同；插件包只差签名。网关：`stage/own-gateway-0.1.139/`，`--build-arg VERSION=0.1.139`，镜像 `sha256:f35c9417…31bf`，二进制 `c02f39bfdeccafa6f2f75cb62c91cdc12887e5e22a5c35606236b75131ec9870` 与 Release `gateway-v0.1.139` 相同。
- 停机重新部署（网关手册“停机重新部署”，所有者要求不等在途请求归零）：清单与 bundle 放进 `publish/sup2api/`；04:59:29.0 `docker compose stop node-a`（在途 1），04:59:31.8 `Exited (0)`；`.env` 备份 `.env.bak-gw138`，`GATEWAY_IMAGE=sup2api-gateway:0.1.139`；**备份** `rel305/backup.sh`：`backups/sup2api-pre-0.1.305-20261120T205931Z.dump`（`pg_dump -Fc`，26,833,980 字节，0600，3 秒，`pg_restore --list` 687 项，sha256 `80e78dd3…4e56`）；04:59:53.9 `docker compose run --rm --no-deps -T node-a redeploy -config /etc/sub2api/shell.json -manifest https://sup2api-gw-releases/sup2api/8054723a….json`（0.9 秒，`revision` 11→12）；04:59:54.8 用临时 `compose.bootstrap.yml` 以 `serve -bootstrap` 启动，05:00:14.1 `/readyz` 200（日志存 `rel305/bootstrap.log`）；05:00:29.3 去掉 override 重建（在途 2），05:00:34.8 就绪。**停服**：`https://sup2api.32.191.20.99.sslip.io/readyz` 04:59:29.4→05:00:13.7 约 44 秒，05:00:30.4→05:00:34.6 约 4 秒。
- 核验：核心 0.1.305、网关 0.1.139；`schema_migrations` 120 条；anthropic 0.4.0、codex 0.2.1、gemini 0.4.0、moderation 0.13.0、openai 0.5.0 enabled（5 次 rollout active），dynweight、mailer、newapi、sub2api、typesafe 只安装，volcengine 卸载并记入已退役键；旧 `plg_*` schema 与角色消失，`plg16384_moderation` 拥有 17 张表；账号 73、分组 1、密钥 2、用户 2 不变。bootstrap 日志的 ERROR 只有预期的旧插件 `was built for an older plugin protocol`（15 行）与 `plugin process exited … signal: killed`（3 行）；另有一条 WARN `plugin signature verification is disabled`。
- chatGPT 分组与粘性会话（`rel305/chatgpt_test.py`，输出 `chatgpt-after.out`；公网入口、临时密钥、模型 `gpt-5.6-terra`，密钥已删）：`/v1/chat/completions` 与 `/v1/responses` 的非流式、流式各一个都是 200、`billed`，落在 4 个不同账号；同一个 `prompt_cache_key` 的三个请求都落在账号 48（`openai-prompt-cache-key`，命中 否/是/是，`cache_read` 0/2816/2816），另一个会话两个请求都在账号 72，第三个会话（chat 非流式）两个都在账号 32；全部由 `codex@0.2.1` 处理，与升级前的基线一致。Responses WebSocket 会话没有在线上实测。
- 巡检脚本 `rel305/check.sh [分钟]`（只读：`/readyz`、版本、插件与重启次数、日志级别、使用记录的成功率与失败类型、账号分布、粘性命中率与缓存读取占比，并与升级前一小时对照）。
- 回滚：单向（迁移 0106–0120）。必须回退时：停网关，`.env` 换回 `.env.bak-gw138`，用上面的备份恢复库，再以核心 0.1.303 的清单启动。

## 2026-11-18 核心 0.1.303（codex 0.1.11 等，迁移 0105）

- Release `core-v0.1.303`（`4414334c8`，清单 `d97809231015c5269addc248f406e8db3851bba4f2f222c4c8c97564a92100a8`，amd64 bundle `cf96d8c6…44c0`）由 `fetch303.sh` 下载到 `stage303/`，核对摘要后放进 `publish/sup2api/`，`docker compose exec -T node-a sub2api-shell import …`；预检只有 node-a、primary-first-v1、无阻断（expected_revision 9）；计划 `4e649809f536490fe8b9dc0f9da79522` 05:15:28→05:15:34，`/readyz` 503 05:15:31.3→05:15:35.3 约 4 秒（`observe303.py`，输出 `plan303.out`）；迁移 0105 于 05:15:33 应用。
- 核验（`verify303.py`、`db303.sh`）：核心 0.1.303；anthropic 0.3.4、codex 0.1.11、gemini 0.3.2、moderation 0.12.1、openai 0.4.3 active、ready、restarts 0（05:15:37 内置同步），dynweight、mailer、volcengine 仍只安装未启用；两个 codex 账号（id 2、3）active、可调度；强制检测无更新；日志无 ERROR。
- 回滚：迁移 0105 改了 schema，不回退核心，出问题修复前进。

## 2026-11-18 核心 0.1.302（mailer 0.1.4，无迁移）

- Release `core-v0.1.302`（`92ca8c469`，清单 `188dc02f01e331299f100dcccc4226a08c32e784415c515637e5f69d88c8ec78`，amd64 bundle `ba765c82…d5d9`）下载到 `stage302/`，核对摘要后放进 `publish/sup2api/`，`docker compose exec -T node-a sub2api-shell import …`；预检只有 node-a、primary-first-v1、无阻断（expected_revision 7）；计划 `ee9a061b7c1c6546f64cef3aba926e19` 03:44:02→03:44:09，`/readyz` 503 03:44:05.8→03:44:09.8 约 4 秒（`observe302.py`，输出 `plan302.out`）。
- 核验（`verify302.py`，读 `/opt/sup2api/ADMIN_CREDENTIALS`）：核心 0.1.302；anthropic、codex 0.1.10、gemini、moderation、openai active、ready、restarts 0，dynweight、mailer、volcengine 仍只安装未启用（mailer 0.1.4 包已存入）；两个 codex 账号 active、可调度；强制检测无更新；日志无 ERROR。
- 回滚：核心回 0.1.301（清单 `8fb8ddbd…b0b6`）建主节点优先计划。

## 2026-11-18 核心 0.1.301（codex 0.1.10，删除 custom）

- 发布前（只读）：custom 账号 0；账号只有两个 `codex_device`（id 2、3）。不备份数据库。
- Release `core-v0.1.301`（`e0a985c81`，清单 `8fb8ddbd75afb13eceaa6041f10bfc145249ed2aa7021df4a9add3369611b0b6`，amd64 bundle `3e632f88…8684` 核对摘要）下载到 `publish/sup2api/`，`docker compose exec -T node-a sub2api-shell import -config /etc/sub2api/shell.json -manifest https://sup2api-gw-releases/sup2api/<清单>.json`；预检只有 node-a、primary-first-v1、无阻断（expected_revision 5）；计划 `bf6597af4f50491e9567509e33d397d8` 01:20:07→01:20:13，`/readyz` 503 01:20:09.7→01:20:13.7 约 4 秒（`observe301.py`，输出 `plan301.out`）；迁移 0104 于 01:20:12 应用（`plugin_key_retirements` 记入 custom）。
- 核验（`verify301.py`）：核心 0.1.301；anthropic 0.3.3、codex 0.1.10、gemini 0.3.1、moderation 0.12.1、openai 0.4.2 active、ready、restarts 0，dynweight、mailer、volcengine 仍只安装未启用；无 custom 类型；两个 codex 账号 active、可调度；强制检测无更新、无错误；日志无 ERROR。
- 回滚：迁移 0104 单向，不回退核心，出问题修复前进。

## 2026-11-17 网关 0.1.138 + 核心 0.1.298（codex 0.1.8）

- 网关：镜像 `sup2api-gateway:0.1.138` 从 ovh 复制（二进制 sha256 `82baa5c2…51f4`，与 Release `gateway-v0.1.138` 一致）；`.env` 备份 `.env.bak-gw137` 后改 `GATEWAY_IMAGE`，22:37:44 重建 node-a（在途 0），22:37:49 `/readyz` 200。
- 核心：Release `core-v0.1.298`（`0bbda1192`，清单 `108d2c7d0115cccdb9f83839be85045ea8ca26fedf6a4fbd9e415e8cff2ff9d7`，amd64 bundle `698a2d21…07a4` 核对摘要）放进 `publish/sup2api/` 导入；预检只有 node-a、primary-first-v1、无阻断；计划 `5598fc2899a37cbd5f7212e118ad618d` 22:40:05→22:40:11，`/readyz` 503 22:40:07.8→22:40:11.8 约 4 秒（`plan298.out`）；codex rollout 到 0.1.8。
- 去掉 `SUB2API_BUILTIN_TRUST_KEY`（备份 `compose.yml.bak-with-trustkey`），22:40:36 重建 node-a，22:40:42 就绪；日志没有 `unknown signing key`，内置插件“run the versions of this release”。这次各内置插件版本都已存在，没有触发新的上传验签；下一个带新内置插件版本的核心会真正走到它。
- 核验：核心 0.1.298、网关 0.1.138；6 个启用插件 active、ready（codex 0.1.8）；codex 认证方式“设备码”“Codex”；三个入口域名 `/readyz` 200；检测无更新、无错误；日志无 ERROR。
- 回滚：核心用 0.1.297 清单 `64bc544f…c431` 建主节点优先计划，并把 `SUB2API_BUILTIN_TRUST_KEY` 加回 compose；网关 `.env` 换回 `.env.bak-gw137` 后重建。

## 2026-11-17 核心 0.1.297（codex 0.1.7），删除 ChatGPT 账号

- 20:40:17（北京时间）经控制台接口软删除 `chatgpt_siwc` 账号 id 1 `gpt-plus-1117-01`（用户要求，codex 0.1.7 删除了这个类型）；之后没有 `chatgpt_siwc` 账号。
- Release `core-v0.1.297`（`f40c7831d`，清单 `64bc544f5b13d683d4565cb4fb5a0fefc60369ed6f0e434457285e857710c431`，amd64 bundle `7222fad2…bfa5` 核对摘要）放进 `publish/sup2api/`，`import -manifest https://sup2api-gw-releases/sup2api/<清单>.json`。
- 预检的计划节点仍是 `["node-a","node-b"]`：网关 0.1.137 会把停用节点放进计划，计划走到它会暂停（停止步骤还要等它的停止确认），而 node-b 已不存在。经用户同意（“继续做”）只改一行 `UPDATE updater.nodes SET stopped = true WHERE cluster_id = 'sup2api-ec2pool' AND node_id = 'node-b' AND NOT enabled`（1 行），再 `remove-node -node node-b`（登记与准入记录删除）；重新预检只剩 node-a。网关 0.1.138（`09ee340f6`）起不再需要这样做。
- 计划 `64d9594ce44007181b36ac7dafa1749c` primary-first-v1 completed，21:16:24→21:16:30；入口 `/readyz` 503 21:16:26.9→21:16:31.0 约 4 秒（`observe.py`，输出 `plan297.out`）。
- 内置插件没有升级：`builtin plugin … upload …: plugin signature: unknown signing key "sup2api-plugins-2026"`。在 `compose.yml` 补 `SUB2API_BUILTIN_TRUST_KEY`（备份 `compose.yml.bak-pre-trustkey`）后 21:17:45 重建 node-a（`/readyz` 约 5 秒后 200），codex rollout 升到 0.1.7、旧包删除；其余内置插件同版本已存在，保留原包（WARN `version already stored with other content`）。
- 核验：核心 0.1.297；anthropic 0.3.3、codex 0.1.7、custom 0.1.1、gemini 0.3.1、moderation 0.12.1、openai 0.4.2 active、ready、restarts 0；codex 账号类型只剩 `codex_device`、`codex_oauth`；三个入口域名 `/readyz` 200；30 分钟内没有请求，5xx 0；强制检测核心、网关无更新、无错误。
- 回滚：核心用 0.1.296 清单 `9fbbdae1f86286fa0b72498f74fb61352403805bc9d7ce4aa46d2f13bc7bcf90` 建主节点优先计划（插件只升不降，codex 留在 0.1.7）。

## 2026-11-17 改为单节点

切换后先按两节点（node-b 在 `127.0.0.1:18082`）运行；用户随后说“ec2pool 单节点就行了”。node-b 先 `yield`（在途 0），`disable-node -id node-b` 停用，停容器，从 `compose.yml` 删掉 node-b 服务与卷（两节点版本留在 `compose.yml.bak-two-nodes`），删除容器、卷 `sup2api-gw_node-b`、`config/node-b.json` 与证书；`switch.sh`、`rollback.sh` 改成单节点。node-a 全程没有中断。
- （网关 0.1.138 起已修：停用节点不进计划，`remove-node` 不再要求 `stopped`。）`remove-node` 删不掉 node-b 的登记：它要求 `updater.nodes.stopped` 为 true 且 5 分钟内没有心跳，而 `stopped` 只由升级计划的停止步骤写入，手动停容器或停用都不写。所以 `updater.nodes` 里留一行 `enabled=false` 的 node-b：预检、网关自更新与更新检测只看已启用的节点，不受影响；控制台节点页（核心心跳）只剩 node-a，升级页的节点列表里会显示停用的 node-b。
- Caddy 曾为 node-b 加过备用上游（`lb_policy first` + `/readyz`），因为 `admin off` 没能 reload，随即用备份 `sup2api-customer.caddy.bak-20261117-pre-node-b` 还原，运行中的配置始终未变。
- 核验：`/nodes` 只有 node-a（核心 0.1.296）；强制检测核心、网关都没有更新、无错误；三个入口域名 `/readyz` 200。

## 2026-11-17 由 deploy/single 切到网关托管，核心 0.1.296 + 网关 0.1.137

- 用户要求“ec2pool 也改成 docker compose 的形式更新上去”，在卡片上选了“网关托管，先发 GitHub 0.1.296”。旧部署：`/opt/sup2api`（`next/deploy/single`，非托管，没有网关），app、app-2 两个核心跑 `sup2api:179142ae6`（自报 0.1.295），插件包存在旧核心的本机目录 `plugins/blobs`。
- 核心基线：GitHub Release `core-v0.1.296`（`cf4718dcb`，含 `179142ae6`），清单 sha256 `9fbbdae1f86286fa0b72498f74fb61352403805bc9d7ce4aa46d2f13bc7bcf90`，amd64 bundle `5a59c505…2777` 下载后核对摘要放进 `publish/sup2api/`。网关镜像 `sup2api-gateway:0.1.137` 从 ovh 复制（二进制 sha256 `fc74f2f2…2618`，与 Release `gateway-v0.1.137` 一致）。
- `switch.sh`（北京时间）：19:25:47 起 releases、停旧 app 与 app-2（pg、redis、market 不停）；19:25:59 把旧 `sup2api_appdata` 卷的 `plugins/blobs/`（11 个包）原样复制到 node-a 卷的 `plugin-blobs/`（托管后核心改从网关取包，不复制则已装插件起不来）；19:26:00 `init -manifest https://sup2api-gw-releases/sup2api/<清单>.json` 建 `updater` schema 并导入基线；19:26:05 node-a `/readyz` 200，19:26:09 node-b 200。入口约 6 秒不可用（流量几乎为 0）。
- 核验：两节点网关 0.1.137、核心 0.1.296（`updater.nodes` 两行 `self_update` true）；anthropic 0.3.3、codex 0.1.6、custom 0.1.1、gemini 0.3.1、moderation 0.12.1、openai 0.4.2 两节点 active、ready、restarts 0（dynweight、mailer、volcengine 原本只安装未启用）；三个入口域名 `/readyz` 200，超管经 https 域名登录、`/plugins`、`/accounts`、`/usage` 200；更新源为默认 GitHub，强制检测核心、网关都没有更新、无错误；日志只有验签关闭与 moderation 钩子匹配未安装平台的 WARN。
- 数据：同一个库、同一个 schema（`ab35f2f6…187d`），没有迁移；新增 `updater` schema，旧核心不读它。
- 回滚：`sh /opt/sup2api-gw/rollback.sh`（停 node-a，卷保留；`/opt/sup2api/compose.sh up -d app` 起旧核心，入口端口相同，Caddy 不用改）。旧 compose、镜像 `sup2api:179142ae6` 与 `sup2api_appdata`/`appdata2` 卷都保留。
