# 计费压测（#50）

验证“取消预扣、缓存余额准入、每个请求一条自动提交的记账语句”（CONTRACTS §63.7、§165）在高流量下不出 503、账对得上。方法与通过标准来自讨论串 #50 定稿设计 §6.3。

**不要在生产库上跑任何一步。** 用与线上同规格的 PostgreSQL（Supabase 分支库、同规格实例）或本地库。

| 文件 | 用途 |
|---|---|
| `pgbench/setup.sql` | 在已有核心表结构的库里建压测夹具：用户 900001..900000+N、各自的 API Key 和余额行、一个账号分组 |
| `pgbench/hot_full.sql` | 一个计费请求：先插一行 `pending` 用量（settler 的做法），再执行记账语句 `billUsageStmt`（两条语句各自自动提交，与核心相同） |
| `pgbench/verify.sql` | 压测后的对账：没有 pending 行、每条计费行恰好一条 `usage:` 流水、Σ total_cost == −Σ 流水 delta、`balance_after` 链连续且等于余额 |
| `pgbench/cleanup.sql` | 删除夹具和压测产生的行 |
| `k6/billing.js` | 端到端：单个 API Key 按固定到达率打网关，上游是 `next/deploy/mock-upstream` |
| `toxiproxy/compose.yml` | 在核心和 PostgreSQL 之间加延迟、断开（故障注入） |
| `local/lat.sh`、`local/run-e2e.sh` | 没有 Docker 时在本机设延迟、跑一次端到端并采集、对账（见 2 节“本机跑”） |
| `../../e2e/loadtest_fixture_test.go` | `LT_FIXTURE=1` 时在核心上建压测用的用户、分组、账号和 API Key |

`hot_full.sql` 里的记账语句抄自设计 §3.2，要与 `server/internal/billing/bill_usage.go` 保持一致，那边改了这里跟着改。

## 1. 单用户上限 X（pgbench）

关键的一步：同一用户的记账语句在 `user_balances` 那一行上串行，单用户上限由提交时的 WAL 刷盘决定（设计 §6.1）。

1. 准备库：核心迁移过的空库（或分支库）。本地可以用 `go run ./cmd/sub2api dev` 起的库，或者把 `server/internal/migrations/*.sql` 依次用 `psql -f` 执行到一个新库（只有 `0097_authz_hardening.sql` 会因为执行器建的临时表报一个错，计费相关的表不受影响）。
2. 先看刷盘：

   ```sql
   SHOW synchronous_commit; SHOW synchronous_standby_names; SHOW fsync;
   ALTER SYSTEM SET track_wal_io_timing = on; SELECT pg_reload_conf();   -- 需要超级用户；托管库在控制台改
   SELECT pg_stat_reset_shared('wal');
   -- 跑完 pgbench 后：
   SELECT wal_sync, wal_sync_time, wal_sync_time / NULLIF(wal_sync, 0) AS avg_sync_ms FROM pg_stat_wal;
   ```

3. 建夹具并跑：

   ```sh
   export PGURL='postgres://...'
   psql "$PGURL" -v users=64 -f pgbench/setup.sql
   # 单个热点用户：TPS 就是单用户上限，X = TPS × 60 × 0.6（留 40% 余量）
   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=1  -f pgbench/hot_full.sql "$PGURL"
   # 64 个不同用户：全局的提交上限
   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=64 -f pgbench/hot_full.sql "$PGURL"
   psql "$PGURL" -f pgbench/verify.sql
   ```

   - `-D ulo/uhi` 选用户范围（1..N，对应 900001..900000+N），每个事务随机挑一个。
   - pgbench 到时间时会停在某个客户端的两条语句之间，所以跑完最多留下 `-c` 行 `pending`，`verify.sql` 第 1 项会显示这个数（端到端压测里这一项必须是 0）。其余三项必须全是 `t`。
   - 客户端到库的 RTT 也会限制 TPS：每个客户端每秒最多 1 /（2 × RTT + 执行）个事务，所以要测锁和刷盘的上限，就在库所在的机器上跑 pgbench。
   - 单用户场景下 `-c` 不是越大越好：同一行上排队的会话越多，PostgreSQL 的行锁交接越慢。本地实测（fsync 开，NVMe）16 个客户端约 3900 TPS，64 个约 2450，128 个约 1700，256 个约 990。核心里同时在跑的记账语句不超过 `SUB2API_BILLING_WORKERS`（建议 16），所以单用户上限 X 用 `-c 16` 的结果，`-c 64` 只是偏保守的下界。
4. 用完 `psql "$PGURL" -f pgbench/cleanup.sql`。

本地冒烟（2026-12-13，testpg：PostgreSQL 16，`fsync=off`、`synchronous_commit=off`，数字只说明脚本能跑，不代表线上）：单用户 16 个客户端 10 秒约 5900 TPS，64 个用户约 1.5 万 TPS，经 toxiproxy 加单向 3ms 后单用户约 1100 TPS（16 个客户端被 RTT 限住）；`verify.sql` 后三项全部为 `t`。

## 2. 端到端（k6）

环境（设计 §6.3 第 2 步）：

- 两台核心，规格与线上一致；独立的 PostgreSQL 16 和 Valkey 8；
- mock 上游：`next/deploy/mock-upstream`（`MOCK_ADDR=0.0.0.0:18080`），建一个指向它的账号（`SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`）。k6 在请求体的 `metadata.mock_delay_ms` / `metadata.mock_status` 里告诉 mock 每个请求的时长和要返回的错误（mock 的规则 4），流式返回 usage；
- 核心到 PostgreSQL 的延迟：`toxiproxy/compose.yml`，核心的 DSN 指向 `<toxiproxy 主机>:15432`：

  ```sh
  PG_UPSTREAM=<pg>:5432 PG_ONE_WAY_MS=3 docker compose -f toxiproxy/compose.yml up -d            # server 场景，R ≈ 6ms
  PG_UPSTREAM=<pg>:5432 PG_UP_MS=15 PG_DOWN_MS=14 docker compose -f toxiproxy/compose.yml up -d  # dmit 场景，R ≈ 29ms
  ```

- 核心：`SUB2API_PG_MAX_CONNS=32`、`SUB2API_BILLING_WORKERS=16`；压测用户的并发上限 ≥ 每秒请求数 × 平均时长（2 万 RPM、2 秒 → 至少 700），余额充足，透支上限按需要设置；
- 对照组：现在的 develop（有预扣），同样的环境。

场景（`k6 run -e BASE_URL=... -e API_KEY=sk-... ... k6/billing.js`）：

| 场景 | 参数 |
|---|---|
| 冒烟 | `-e SCENARIO=smoke`（300 RPM，1 分钟） |
| 阶梯找拐点 | `-e SCENARIO=step`（默认 5k→10k→20k→30k→40k RPM，每级 5 分钟；`STEPS`、`STEP_DURATION` 可改） |
| 2 万 RPM 稳态 30 分钟 | `-e SCENARIO=steady -e RPM=20000 -e DURATION=30m`（阈值：`status_503`、`billing_busy` 为 0，否则 k6 以非零退出） |
| 40% 上游错误 | 稳态加 `-e ERROR_RATE=0.4`（`ERROR_STATUS` 默认 529，可改 429、500） |
| 两个节点各 50% | 两个 k6 分别打两台核心，各 `RPM=10000`；或在前面放负载均衡 |
| 故障注入 | 稳态期间：`kill -9` 一个核心；`curl -X POST <toxiproxy>:8474/proxies/pg -d '{"enabled":false}'` 断开 10 秒再 `{"enabled":true}`；`curl -X POST <toxiproxy>:8474/proxies/pg/toxics/pg_down -d '{"attributes":{"latency":50}}'` 把延迟升到 50ms；重启 Valkey |

其他参数：`ENDPOINT=openai` 改打 `/v1/chat/completions`；`MODEL`；`MEDIAN_MS`（上游时长中位数，默认 2000，对数正态分布）；`MAX_VUS`。k6 输出的 `completed_ok` 是成功完成的请求数，`status_503`、`billing_busy`（503 且正文含 "billing is busy"）、`status_402`、`status_429` 分别计数。

本地冒烟（2026-12-13）：k6 v1.4.2 直接打 mock-upstream（不经核心），300 RPM、15 秒、`ERROR_RATE=0.2`，75 个请求 60 个成功、15 个 529，脚本本身没有问题。

### 本机跑（没有 Docker）

2026-12-13 的本地压测就是这样跑的（结果见讨论串 #50 的 loadtest-report.md）：

1. PostgreSQL 16：`initdb` 一个新库，`fsync=on`、`synchronous_commit=on`、`shared_preload_libraries=pg_stat_statements`、`max_connections=400`；Valkey：`valkey-server --port <端口> --save ''`。
2. toxiproxy：从 GitHub Release 下 `toxiproxy-server` 单文件，`toxiproxy-cli create -l 127.0.0.1:<代理端口> -u 127.0.0.1:<PG 端口> pg`；`local/lat.sh <单向 ms>` 设两个方向的延迟（`TOXI` 指 API 地址）。
3. mock 上游：`cd next/deploy/mock-upstream && go build && MOCK_ADDR=127.0.0.1:<端口> ./mock-upstream`。
4. 核心：在 `next/plugins/anthropic` 里（先放一个占位的 `ui/native/dist/entry.js`），带 `DATABASE_URL=<经 toxiproxy 的 DSN>`、`REDIS_URL`、`SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`、`SUB2API_PG_MAX_CONNS=32`、`SUB2API_BILLING_WORKERS=16` 执行 `sub2api-plugin dev --core <sub2api> --no-watch --state <目录> --addr 127.0.0.1:<端口>`。对照组用 develop 构建的 `sub2api` 和另一个库。
5. 夹具：`cd next/e2e && LT_FIXTURE=1 E2E_BASE_URL=... E2E_ADMIN_EMAIL=admin@sub2api.localhost E2E_ADMIN_PASSWORD=<state>/secrets.json 的 admin_password E2E_MOCK_URL=<mock> E2E_MOCK_INTERNAL_URL=<mock> E2E_NODE_URLS=<核心> go test -run TestLoadtestFixture -v .`，打印 USER_ID、MODEL、API_KEY。再把并发上限调大（测试库里直接改，然后重启核心）：`UPDATE users SET max_concurrency = 5000 WHERE id = <USER_ID>; UPDATE accounts SET max_concurrency = 100000 WHERE id = <ACCOUNT_ID>;`。
6. 一次运行：`PGURL=<直连 PG> BASE_URL=<核心> API_KEY=... USER_ID=... MODEL=... TOXI=<toxiproxy API> bash local/run-e2e.sh new-15ms 15 5000,10000,20000 2m`。输出在 `out/<标签>/`：k6 结果、每秒的 pending 行数和锁等待、积压清零用时（`drain.txt`）、对账（`recon.txt`：计费总额、`usage:` 流水总额、计费行数、流水行数、重复的幂等键数）、记账延迟（`bill_ms.txt`）、`verify.sql` 输出。
   - develop（有预扣）每个请求写三条流水（预扣、退还、`usage:`），`verify.sql` 第 3 项把预扣也算作 `kind='usage'`，在对照组上会是 `f`，看 `recon.txt` 和余额前后差即可。

## 3. 采集

- k6 的状态码与延迟（上面的计数器、`request_ms` 分位数）；
- `pg_stat_statements` 前后差（开始前 `SELECT pg_stat_statements_reset();`）：缓存命中时准入阶段没有计费语句；记账语句（`WITH billed AS (UPDATE usage_logs ...`）的调用数 ≈ 计费请求数；
- `pg_stat_activity` 里的锁等待：`SELECT wait_event_type, wait_event, count(*) FROM pg_stat_activity GROUP BY 1, 2;`，每秒采一次；
- 核心的计数器（设计 §3.6：`billing_worker_queue_len`、`bill_usage_seconds`、`bill_usage_applied_total`、`usage_pending_oldest_seconds`、`usage_failed_exhausted_rows`、`billing_overdraft_events_total`），在节点状态或日志里；
- 记账延迟（请求结束到 billed）：usage 行没有 billed 时间，`created_at` 是请求开始的时间，所以用流水的 `created_at` 减去 usage 的 `created_at + latency_ms`（直接相减会把上游耗时也算进去）：

  ```sql
  SELECT percentile_cont(ARRAY[0.5, 0.99]) WITHIN GROUP (ORDER BY extract(epoch FROM l.created_at - u.created_at) * 1000 - u.latency_ms) AS bill_ms
  FROM usage_logs u JOIN balance_ledger l ON l.idempotency_key = 'usage:' || u.request_id
  WHERE u.user_id = <压测用户> AND u.created_at >= '<开始时间>';
  ```

- 压测结束 2 分钟后对账：`psql "$PGURL" -v lo=<用户 id> -v hi=<用户 id> -f pgbench/verify.sql`，再核对 k6 的 `completed_ok` 与 `SELECT count(*) FROM usage_logs WHERE user_id = <压测用户> AND created_at >= '<开始时间>' AND success`。

## 4. 通过标准

1. 2 万 RPM 稳态期间 503 为 0（不再出现 "billing is busy"）；
2. 记账延迟 p99 ≤ 300ms（R=6ms）或 ≤ 1s（R=29ms），记账队列长度 p99 < 200；
3. 对账零偏差：k6 成功完成的请求数 == usage 行数；`Σ billed total_cost == 余额减少量 == −Σ usage: 流水 delta`；压测结束后 2 分钟内没有 pending 行（`verify.sql` 四项全为 `t`）；
4. 故障注入之后第 3 条仍然成立：不重复扣；只丢 kill 那一刻还在插入前队列里的记录，数量与日志（`logLost`）一致；
5. 阶梯场景测出的拐点与第 1 步的 X 偏差在 30% 以内；
6. 对照组（develop）在几百 RPM 就出现 503，证明环境能复现原来的问题。
