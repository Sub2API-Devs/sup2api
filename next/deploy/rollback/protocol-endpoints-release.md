# 插件协议 4 核心：迁移 0132（一个协议多个端点）的发布手册（草稿）

带迁移 `0132_merge_protocol_endpoints.sql` 的核心版本（插件协议 4，核心 0.3.0 起，设计 `next/docs/DESIGN-2026-12-05-PROTOCOL-ENDPOINTS.md`）用这份手册。所有环境升级完、确认不再回退后，删除本文件和同目录的 `protocol-endpoints-precheck.sql`。

## 这次升级改变了什么

- 协议从 13 个并成 11 个：`openai.images_edit` 并入 `openai.images`，`gemini.stream_generate` 并入 `gemini.generate`。协议是管理员配置、计费统计、转换器选择的单位；端点（生图 / 改图、`generateContent` / `streamGenerateContent`）只决定怎么解析请求、发上游、写回答。
- **合并后开一个就是开两个端点**：账号上开了 `openai.images` 就同时接生图和改图，开了 `gemini.generate` 就同时接非流式和流式。升级前只开了其中一个的账号，升级后会开始接另一个端点的请求（第一节的 `one_of_pair`）。
- 迁移 0132 把库里所有存协议 id 的地方改成新 id，列表里两个都有的只留一个（留在先出现的位置）。**历史也改写，不留别名**（所有者已同意）：

  | 表 | 列 | 做法 |
  |---|---|---|
  | `accounts` | `protocols`、`extra_protocols`、`model_protocols` 每个条目的 `protocols`、`last_test_protocol` | 改名、去重保序；`protocols` 为 NULL 的仍是 NULL。之后 `extra_protocols` 再去掉账号类型现在自己声明的合并协议（按插件启用版本的清单，见第一节 `one_endpoint_type`），`protocols` 不为 NULL 的账号把它追加到 `protocols` 末尾（已有就不重复），为 NULL 的不变 |
  | `settings` | `failure_policy`、`failure_policy_history` 里每条规则的 `match.protocols` | 改名、去重保序；`revision` 不变 |
  | `sticky_rules` | `match.protocols` | 同上（内置规则启动时按新平台定义重写，管理员改过的靠迁移） |
  | `protocol_converter_choices` | 主键 `(protocol, side)` | 旧 id 那行：新 id 已有同一侧的选择就删掉旧行（保留新 id 的选择），否则改名 |
  | `plugin_versions` | `converter_choices` 的键 `"<协议>/inbound"` | 同上：新键已有就丢旧键，否则改名 |
  | `async_tasks`、`task_submission_receipts` | `protocol` | 改名 |
  | `usage_logs` | `protocol`、`upstream_protocol`、`conversion.hops` | 一条 `UPDATE` 改写这三处任一处有旧 id 的行（`hops` 里任何一跳都算）；`hops` 是路径，只改名不去重（形式转换的 `["gemini.stream_generate","gemini.generate"]` 成为 `["gemini.generate","gemini.generate"]`） |
  | `usage_hourly` | `protocol` | 改名后同一个键（小时 + 各维度）上的行合并，各计数列相加 |

- 不改的：`audit_logs`、`notifications`、事件 outbox `events`（当时的记录）；`plugin_versions.manifest`（已发布的包原样保存）；`accounts_protocols_backup_0130`（只有 0130 的回滚脚本读它，过了 0132 不能再用那个脚本，见第五节）；插件自己的表（例如审核插件 `plg_moderation__events.protocol`，归插件迁移管）。
- 插件线协议 3 → 4：**全部插件同版**。按协议 3 构建的包（包括商店里还没有协议 4 版本的第三方插件）在新核心上加载不了，账号类型也就不服务，直到装上协议 4 的版本。

## 一、停机前：预检

在线上库执行（一条 `SELECT`，在只读事务里跑，要在升级**之前**跑）：

```sh
PGOPTIONS='-c default_transaction_read_only=on' \
  psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 --csv \
  -f next/deploy/rollback/protocol-endpoints-precheck.sql > protocol-endpoints-precheck.csv
```

它会全表扫一遍 `usage_logs`（数一下要改写的行），有只读副本就在副本上跑，否则挑流量低的时候。每行一条，按 `section` 分四类：

| `section` | 含义 | 要做的事 |
|---|---|---|
| `old_ids` | 每个表、列一行：`subject` 是 `表.列`，`rows` 是含旧 id 的行数（0 也列出） | 记下 `usage_logs.protocol\|upstream_protocol\|conversion` 和 `usage_hourly.protocol` 的数，用来估停机时长（第二节），升级后对照（第三节） |
| `one_of_pair` | 未删除的账号（`account_id`、`account_name`、`account_state`）在某处（`field`：`protocols`、`extra_protocols` 或 `model_protocols[i]`，`models` 是该条目点名的模型）只开了 `has`、没开 `gains`；或者一条规则的 `match.protocols` 只写了 `has`、没写 `gains`（`subject` 是 `failure_policy`，`field` 是 `retry_rules/<id>` 或 `account_rules/<id>`；`subject` 是 `sticky_rules`，`field` 是规则名） | **要看**：升级后账号同时接 `gains` 的端点。例如只开 `openai.images` 的账号开始接改图，只开 `openai.images_edit` 的账号开始接生图；Gemini 同理。不想要的，升级后在账号上整体关掉这个协议，或换账号承接。**只写了一个旧 id 的规则迁移后会同时匹配另一端点的请求**（故障策略的重试 / 换号规则、粘性规则都是）；不想要的，升级后改规则的匹配条件 |
| `converter_choice` | 旧 id 上的转换器选择，`subject` 是 `协议/侧`，`has` 是它的提供者。`field` = `renamed`：改到新 id 上，这个提供者从此负责合并后的整个协议；`dropped`：新 id 已有自己的选择（提供者是 `gains`），旧的这条丢掉 | 逐条核对 `renamed` 的提供者能处理合并后协议的**两个**端点（它原来只负责其中一个：改图或流式）；不能的，升级后在“协议与转换”页改选别的提供者 |
| `one_endpoint_type` | 已安装插件的启用版本里，只声明了一对端点之一的账号类型（`subject` 是 `插件/类型`，`field` 是平台，声明了 `has`、没声明 `gains`；`rows` 是它未删除的账号数） | 内置插件都没有这种类型。第三方插件有的话，问作者协议 4 版本怎么声明。合并后的协议成了这个类型自己声明的协议：它的账号若在 `extra_protocols` 里开了另一个 id，迁移按这一版清单把它从 `extra_protocols` 去掉（声明的协议不能写在那里），`protocols` 不为 NULL 的账号把它追加进 `protocols`（开一个就是开两个），所以这样的账号原来只接改图（或流式）的，升级后两个端点都接；它们也列在 `one_of_pair`（`field` 是 `extra_protocols`） |

`protocols` 为 NULL（声明的协议全开）的账号不会以 `protocols` 字段出现在 `one_of_pair`：声明的协议它们本来就两个都开；它们的 `extra_protocols` 或 `model_protocols[i]` 只写了一个 id 时，照样以那个字段列出。

## 二、停机窗口

照 `next/deploy/gateway/README.md` 的“停机重新部署”和 CHANGELOG 里 0.2.0 那一节的做法（Host API 不变，但插件协议变了，旧内置插件在新核心上加载不了，计划升级带不过去）：

1. **关 newapi 上接 sup2api 的渠道**（例如 392，以及其他指向本站的渠道），看本站请求量降到 0、在途请求结束，再往下走。记下每个渠道原来的状态，第三节恢复时照原样恢复（原来就是停用的保持停用）。
2. **存统计基线**（第三节第 3 步对照用）。先等汇总追上：`SELECT count(*) FROM usage_hourly_dirty` 为 0（汇总任务每分钟跑一次）。再记下比对的范围，升级后用同一份：
   - `usage_logs` 当前最大的 `id`（`MAXID`）：升级后的请求 `id` 都比它大，不进比对；
   - 汇总覆盖的小时 `[LOW, HIGH)`（`usage_hourly_state`）。从没汇总过时它那一行（0092 建表时插入）的 `low`、`high` 都是 NULL，下面的命令记成 `0 0`，`usage_hourly` 那部分输出为空，只比 `usage_logs`；
   - 当时还没结清的行（`billing_status` 不是 `billed`、`free`：`pending`、`failed` 待记账，`reserved` 预扣待对账）的 `id`，存进 `usage-unsettled.txt`。升级后它们记账或对账结清会改费用，比对时排除这些行，`usage_hourly` 也不比它们所在的小时。

   ```sh
   psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 -A -t -F ' ' -o usage-span.txt -c "
     SELECT (SELECT coalesce(max(id), 0) FROM usage_logs),
            coalesce((SELECT extract(epoch FROM low)::bigint FROM usage_hourly_state), 0),
            coalesce((SELECT extract(epoch FROM high)::bigint FROM usage_hourly_state), 0)"
   psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 -A -t -o usage-unsettled.txt -c "
     SELECT coalesce(array_agg(id ORDER BY id), '{}') FROM usage_logs WHERE billing_status NOT IN ('billed', 'free')"
   read MAXID LOW HIGH < usage-span.txt    # 升级后在同一目录用同一份 usage-span.txt、usage-unsettled.txt
   PGOPTIONS='-c default_transaction_read_only=on' psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 --csv \
     -v maxid="$MAXID" -v low="$LOW" -v high="$HIGH" -o usage-before.csv <<'SQL'
   \set unsettled `cat usage-unsettled.txt`
   WITH unsettled_hour AS (
       SELECT DISTINCT date_trunc('hour', created_at, 'UTC') AS hour FROM usage_logs WHERE id = ANY (:'unsettled'::bigint[])
   )
   SELECT 'usage_hourly' AS source, NULL::date AS day,
          CASE protocol WHEN 'openai.images_edit' THEN 'openai.images' WHEN 'gemini.stream_generate' THEN 'gemini.generate' ELSE protocol END AS protocol,
          sum(requests) AS requests, sum(total_cost) AS total_cost
     FROM usage_hourly
    WHERE created_at >= to_timestamp(:low) AND created_at < to_timestamp(:high) AND created_at NOT IN (SELECT hour FROM unsettled_hour)
    GROUP BY 3
   UNION ALL
   SELECT 'usage_logs', (created_at AT TIME ZONE 'UTC')::date,
          CASE protocol WHEN 'openai.images_edit' THEN 'openai.images' WHEN 'gemini.stream_generate' THEN 'gemini.generate' ELSE protocol END,
          count(*), sum(total_cost)
     FROM usage_logs WHERE id <= :maxid AND id <> ALL (:'unsettled'::bigint[])
    GROUP BY 2, 3
    ORDER BY 1, 2, 3;
   SQL
   ```

   `usage_logs` 那部分整表扫一遍，按预检的行数估时间。核心不会自动删除使用记录；从这一步到第三节比对完，下面这些都不要做，否则 `diff` 会出现与迁移无关的差异：

   - 运营方自己清理旧使用记录或 `usage_hourly` 的脚本、定时任务：删掉的行会让 `usage_logs` 的计数变少，删除触发器还会让那些小时的汇总重算；
   - 管理员给按预扣记账的请求退款或重新对账（`POST /usage/:id/refund`、`POST /usage/:id/reconcile`）：它们改的是已记账（`billed`）、不在 `usage-unsettled.txt` 里的行，退款把行改成 `free`、费用清零，重新对账让它回到待对账、再按新的答复记账，`total_cost` 都会变。
3. 第三方插件（商店插件）还没有协议 4 版本的，先在插件页停用（不要卸载）。
4. 没有在途计划（`sub2api-gateway status`）。
5. 停掉全部节点（`docker compose stop`，确认容器都已退出）。
6. **备份数据库**（`pg_dump -Fc`，记下文件、大小、sha256）。这是唯一的回退手段。
7. 新网关镜像（若这次也换网关）换进 `.env`，备份旧 `.env`。
8. 等 20 秒让心跳过期，执行 `redeploy -manifest <核心清单 URL>`（或 `-digest`）。
9. 主节点以 `serve -bootstrap` 启动：迁移 0132 在这一步执行。`/readyz` 200 后去掉 override 重建；再启动其余节点。日志里旧内置插件的 `was built for an older plugin protocol` 是预期的，内置插件升级完就不再出现。
10. 逐个装上第三方插件的协议 4 版本。

**0132 的耗时**主要是 `usage_logs` 那一条 `UPDATE`：

- `protocol` 上没有索引，整表顺序扫一遍；只有预检里 `usage_logs` 那一行的行数会被写。被写的每一行产生一个新版本，表和 WAL 大约各增长“行数 × 平均行大小”，事务提交前一直占着，确认磁盘余量够两倍以上。
- 迁移在这条语句前后临时关掉 `usage_logs` 上的触发器 `usage_hourly_mark_update`（同一事务里再打开），所以不会为每一行历史写一个“这小时要重算”的标记；`usage_hourly` 由迁移直接合并，结果与重算相同。其他触发器（账号用量、API Key 额度）只跟计费列，不会触发。
- 量级参考：几十万行通常在一分钟内；上千万行可能要数分钟到十几分钟。**`usage_logs` 大（预检行数上百万）的先演练计时**：用最近一份备份恢复出一个库，在上面跑 `psql "$SCRATCH_URL" -X -1 -v ON_ERROR_STOP=1 -f next/server/internal/migrations/0132_merge_protocol_endpoints.sql`（`-1` 让它像迁移执行器一样在一个事务里跑），记下耗时和表、WAL 的增长，再据此定停机窗口。迁移在一个事务里，失败就整体回滚，库保持升级前的样子，可以修好后重启主节点再跑。
- 有备库（流复制）的：这次 `UPDATE` 的 WAL 全要传到备库，备库会落后；复制槽会让主库留着这些 WAL 直到备库追上，主库磁盘要按“WAL 增长”再留余量（看 `max_slot_wal_keep_size`，设了上限的槽超限会失效，备库要重建）。迁移后看 `pg_stat_replication` 的 `replay_lag` 回到平常，再恢复流量；读备库的统计在追上前是旧数据。
- 锁等待上限 10 秒（`lock_timeout`）；停机后没有别的连接，正常拿得到。
- 升级后可以择机 `VACUUM (ANALYZE) usage_logs;`（不在迁移里做，不影响正确性）。

## 三、升级后核验

1. 迁移记录 132 条，`0132_merge_protocol_endpoints.sql` 在内。
2. 重跑预检，`old_ids` 各行都是 0（其余各节在升级后没有意义，不用看）。
3. 统计没有变：在第二节第 2 步的目录里 `read MAXID LOW HIGH < usage-span.txt` 取回升级前的范围，把那一步最后一条 `psql`（连同 `usage-unsettled.txt`）改成 `-o usage-after.csv` 再跑一次，`diff usage-before.csv usage-after.csv` 应当为空：`usage_hourly` 合并只改了键，合计不变；`usage_logs` 只改了协议列。升级前没结清的行和它们所在的小时、升级后的请求都不在比对里，所以对账、记账照常进行也不会造成差异。
4. 抽查预检 `one_of_pair` 里的几个账号：编辑页能打开、保存；协议里只剩新 id。
5. 冒烟：一个 Gemini 账号的 `generateContent` 与 `streamGenerateContent`，一个 OpenAI（或 grok_build、codex）账号的生图与改图，结果 200、`billed`，使用记录里协议是 `gemini.generate` / `openai.images`。
6. 全部插件 active、restarts 0，日志 ERROR 0，没有 `manifest validation failed`。
7. 确认无误后**恢复第二节第 1 步关掉的 newapi 渠道**，看请求恢复、成功率正常。

## 四、回退

0132 单向：旧核心和协议 3 的插件不认识合并后的 id（例如旧核心会把 `gemini.generate` 的流式请求当成没开），历史也已改写，没有回滚脚本。首选修复前进。

必须回到旧版本时，只能**整库恢复**：newapi 渠道保持关闭（已经恢复的先照第二节第 1 步再关掉）→ 停掉全部节点 → 用第二节第 6 步的备份恢复数据库（升级后的使用记录、账号与配置修改全部丢失）→ `.env` 换回旧网关 → `redeploy -digest <旧核心摘要>` → 主节点 `serve -bootstrap` → 其余节点 → 启用升级前停用的插件 → 冒烟、看日志（同第三节第 5、6 步，协议是旧 id），**确认无误后再恢复 newapi 渠道**（照原样恢复）。

## 五、和 0130 手册的关系

`extra-protocols-rollback.sql`（0130 的回滚脚本）在 0132 之后不能再用：它会把 `accounts_protocols_backup_0130` 里的旧 id 写回账号。过了 0132 的库只能按第四节整库恢复。
