# 相似拦截缓存的 PostgreSQL 表（供迁移 0015 使用）

本包（`internal/moderation/sim`）只做算法，不碰数据库。下面三张表由接入任务写进
`migrations/0015_sim_index.sql`（只加不删，脚本幂等：`CREATE TABLE IF NOT EXISTS`、
`CREATE INDEX IF NOT EXISTS`），模型放 `internal/model`，`sub2api-plugin db check` 对照。
表名按插件规则以 `plg_moderation__` 开头。方案见讨论串 33 `plan.md` 第 3 节。

## plg_moderation__sim_entries（正例：被拦过的残差）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | `bigserial PRIMARY KEY` | 条目 id，即内存索引里的 id（`Index.Add` 的 `id`） |
| `scope` | `text NOT NULL` | 与精确缓存同一 scope（epoch + 流程 + 指纹），换配置或清空缓存时整体作废 |
| `hit_id` | `text NOT NULL` | 精确缓存的命中集合 id（来源命中） |
| `event_id` | `bigint` | 来源审核记录（`events.id`），记录详情“与记录 #N 相似”用；可空 |
| `residual` | `text NOT NULL` | 残差原文（`ResidualConfig.Residual` 的结果，存前经 `pgText`），差异高亮用 |
| `shingles` | `bytea NOT NULL` | 残差 shingle 集合，`EncodeShingles`（每个 8 字节小端，升序）；精排时按 id 取回再 `DecodeShingles` |
| `residual_count` | `integer NOT NULL` | 残差 shingle 数（= `len(shingles)/8`），便于统计与筛选 |
| `signature` | `bytea NOT NULL` | `Signature.Encode(K)`，516 字节：版本、K、2 个保留字节、128 个 uint32 小端；载入时 `DecodeSignature(b, K)`，版本或 K 不符的行跳过并计数（换算法后需重建） |
| `strength` | `text NOT NULL DEFAULT 'auditor'` | `auditor` / `confirmed` / `review_only`（`ParseStrength`），`CHECK (strength IN (...))` |
| `state` | `text NOT NULL DEFAULT 'active'` | `active` / `deleted`（误拦累计 ≥2 次或来源记录被复审为误拦时置 deleted，由清理任务物理删除） |
| `fp_count` | `integer NOT NULL DEFAULT 0` | 被标误拦的次数 |
| `created_at` | `timestamptz NOT NULL DEFAULT now()` | |
| `expires_at` | `timestamptz NOT NULL` | TTL 跟 `verdict_cache_days` |
| `last_hit_at` | `timestamptz` | 最近一次相似命中（容量淘汰按它，内存里由 `Index.Touch` 维护，定期回写） |

索引：
- `(scope, id)`：节点启动按 scope 载入、按 id 游标每 5 秒轮询增量（`WHERE scope = ? AND id > ?`）。
- `(hit_id)`：命中被复审为误拦/确认时找到它产生的条目。
- `(expires_at)`：清理过期。
- 状态或强度变化（降级、删除）不改 id，轮询抓不到，靠广播 `sim.changed`（带 scope + id + 新状态）同步；
  为让轮询也能兜底，建议再加 `updated_at timestamptz NOT NULL DEFAULT now()` 和 `(scope, updated_at)` 索引，
  轮询条件改为 `updated_at > ?`。

## plg_moderation__sim_negatives（负例：管理员标为误拦的相似拦截）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | `bigserial PRIMARY KEY` | 负例 id（`Matcher.Neg` 索引里的 id） |
| `scope` | `text NOT NULL` | 同上 |
| `event_id` | `bigint` | 被标误拦的审核记录 |
| `entry_id` | `bigint` | 当时命中的正例条目（可空） |
| `residual` | `text NOT NULL` | 误拦文本的残差 |
| `shingles` | `bytea NOT NULL` | 同 `sim_entries.shingles` |
| `signature` | `bytea NOT NULL` | 同 `sim_entries.signature` |
| `created_at` | `timestamptz NOT NULL DEFAULT now()` | |
| `expires_at` | `timestamptz NOT NULL` | 与正例同一 TTL |

索引：`(scope, id)`、`(expires_at)`。

## plg_moderation__sim_stop_shingles（停用 shingle：高频模板）

| 列 | 类型 | 说明 |
|---|---|---|
| `hash` | `bigint PRIMARY KEY` | shingle 哈希（uint64 按位存成 int64） |
| `df` | `integer NOT NULL` | 出现在多少条放行记录里（种子模板记 0） |
| `source` | `text NOT NULL` | `df`（由放行记录统计）/ `seed`（`SeedTemplates`） |
| `built_at` | `timestamptz NOT NULL DEFAULT now()` | 本次重建时间 |

每天由 cleanup 任务用 `BuildStopSet(docs, maxDF, minDocs, SeedTemplates, K)` 重建（建议 `maxDF=0.005`、
`minDocs=3`），整表替换；各节点载入后 `Matcher.SetStop`。条目保留建条目时的 shingle，
精排时两侧都按当前停用集合剔除，所以停用集合更新后不必重建条目（签名仍是旧停用集合下算的，
只影响候选召回的估计值）。

## 与代码的对应

- 写条目：`Matcher.BuildEntry(residual)` → `ok=false`（残差 shingle < `MinIndex`=15）就不写；
  否则写 `shingles=EncodeShingles(e.Shingles)`、`signature=e.Signature.Encode(cfg.K)`、
  `residual_count=e.Residual()`。只有审核器或人工判过的内容能写，相似规则拦下的请求不写（禁止传递）。
- 载入：每行 `DecodeSignature` 后 `Matcher.Pos.Add(scope, id, &sig, strength)`；负例进 `Matcher.Neg`。
- 查询：`Matcher.Match(ctx, scope, residual, fetch)`，`fetch(ctx, neg, ids)` 按 id 从对应表取 `shingles`。
- 签名算法变了（`SignatureVersion` 升级）要按 `residual` 重新计算全部 `shingles` 和 `signature`。
