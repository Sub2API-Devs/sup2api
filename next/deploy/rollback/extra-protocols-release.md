# 协议 3 核心：迁移 0130（适配协议改为账号的额外开放协议）的发布与回滚

带迁移 `0130_adapted_to_extra_protocols.sql` 的核心版本（插件协议 3，核心 0.2.0 起）用这份手册。它只讲账号数据这一块：升级前的预检、迁移做了什么、怎么核验、怎么回滚。整个大版本的停机步骤（镜像、插件发布顺序、冒烟）见设计 #25 的 §K.6，这里只在用到的地方引用。所有环境升级完、确认不再回滚后，删除本文件和同目录的 `extra-protocols-precheck.sql`、`extra-protocols-rollback.sql`，并另开迁移删掉备份表 `accounts_protocols_backup_0130`。

## 这次升级改变了什么

- 升级前：账号类型可以在清单里用 `adapted` 声明“同平台适配”的端点（codex 账号回答 `/v1/chat/completions` 和两个生图端点，Azure 的 `azure_deployment` 回答 `/v1/responses`）。这些协议算账号的本平台协议，默认开放，受账号的 `protocols` 限制。
- 升级后：没有 `adapted`。账号类型只声明原生协议；其余协议一律经转换，要在账号上勾选才开放，存在新列 `accounts.extra_protocols`（迁移 0128）。`protocols` 只管声明协议。`model_protocols`（按模型限定）语义不变：被点名的模型只看条目，勾选对它不起作用。
- 迁移 0130 把存量账号原来靠 `adapted` 开放的协议搬进 `extra_protocols`，目标是**每个账号在每个模型、每个协议上，升级前提供的升级后照样提供，升级前不提供的升级后照样不提供**：

  | 账号（只涉及下面三个类型） | 迁移动作 |
  |---|---|
  | `protocols` 为 NULL（全部开放） | `extra_protocols` := 该类型的全部适配协议，其余不动 |
  | `protocols` 是数组 | `extra_protocols` := 数组里出现的适配协议，并把它们移出 `protocols` |
  | `protocols` 是数组，且某个适配协议**不在**数组里 | 再把这个协议从 `model_protocols` 的每个条目里删掉。升级前它被 `protocols` 关着，条目列了也不提供；升级后只看条目，不删就会被重新打开 |
  | 上一行把某个条目删空 | 条目保留，协议列表为空：这些模型升级前后都不在任何协议下提供。见第一节的 `emptied_entry` |

  适配协议表写死在迁移里：

  | 账号类型 | 适配协议 |
  |---|---|
  | `codex/codex_oauth`、`codex/codex_device` | `openai.chat`、`openai.images`、`openai.images_edit` |
  | `azure_openai/azure_deployment` | `openai.responses` |

- 迁移同时建备份表 `accounts_protocols_backup_0130(id, protocols, model_protocols, backed_up_at)`，存这三个类型的每个账号迁移前的两列，回滚脚本靠它恢复。已删除的账号也照搬、照备份。
- 其他类型的账号不动，`extra_protocols` 为空；跨平台转换仍然只按 `model_protocols` 开放，与升级前一致。
- **第三方插件**：别的插件的账号类型如果用了 `adapted`，迁移不知道它适配了什么，这些账号升级后不再回答那些端点，直到管理员在账号上勾选（第一节的 `unknown_type`）。
- 通过 API 新建账号不带 `extra_protocols` 时一个都不开。仓库外的批量创建工具要在停机前改成显式带这个字段（§K.6 第 6 步）。

## 一、停机前：预检

在线上库执行（只读，一条 `SELECT`，可以在只读副本上跑；它只读旧核心已有的列，所以要在升级**之前**跑，升级后账号已搬完，输出没有意义）：

```sh
psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 --csv \
  -f next/deploy/rollback/extra-protocols-precheck.sql > extra-protocols-precheck.csv
```

每行一条，按 `section` 分三类：

| `section` | 含义 | 要做的事 |
|---|---|---|
| `moved` | 上表三个类型的账号。`protocols_now` 是现在的 `protocols`，`extra_protocols_after` 是迁移后会勾上的协议，`protocols_after` 是迁移后的 `protocols`。两列协议里 `all` 表示 NULL（声明协议全部开放），空表示一个都不开 | 不用处理。留着这份 CSV，升级后按第三节核对 |
| `emptied_entry` | 账号（`account_id`、`account_name`）的一个 `model_protocols` 条目（`models` 列出它点名的模型）只列了被 `protocols` 关掉的适配协议，迁移后协议列表为空 | **要处理**，见下 |
| `unknown_type` | 已安装的其他插件里，清单还带 `adapted` 的账号类型（`account_type`）；`adapted` 列出它适配的端点，`accounts` 是这个类型未删除的账号数 | **要处理**，见下 |

`account_state` 是 `deleted`（账号已删除，不用处理）或账号现在的状态。

**`emptied_entry` 的处理办法。** 这些模型现在就不在任何协议下提供（条目只列了已关闭的协议），迁移不改变这一点。但 API 不接受协议列表为空的条目（`required`），升级后这个账号在改掉该条目之前无法保存任何修改。对每一行，在账号编辑页“模型的协议限定”里二选一：

- 给这个条目填上要提供的协议（想让这些模型在某个协议下提供时）；
- 删掉这个条目（这些模型就和未点名的模型一样，按账号的 `protocols` 与额外开放协议提供）。

升级前改或升级后改都可以。升级前改完后重跑预检，确认这一类没有行了。

**`unknown_type` 的处理办法。** 向插件作者要“类型 → 适配协议”的对应，然后二选一：

- 升级后由管理员在这些账号上手动勾选对应的额外开放协议（账号数少时）；
- 账号多时，升级后按下面的模板批量补（把插件 key、类型和协议换成实际值；`protocols` 为数组的账号要像 0130 一样逐个判断，不要直接套）：

  ```sql
  UPDATE accounts SET extra_protocols = ARRAY['<协议>']
   WHERE plugin_key = '<插件>' AND type = '<类型>' AND protocols IS NULL AND extra_protocols = '{}';
  ```

这类插件本身也要有协议 3 的新版本才能加载（旧版本会被新核心拒绝），所以它们的账号在装上新版本之前本来就不服务。

## 二、停机窗口

顺序按 §K.6 第 7–9 步：停网关 → **备份数据库** → 部署新核心（主节点启动时执行迁移 0128 起的全部新迁移，0130 在其中）→ 逐个安装商店插件的新版本 → 冒烟。

- 0130 只在这三个类型的账号上做一次 `UPDATE`，并写等量的备份行，锁等待上限 10 秒；账号表不大，耗时可以忽略。
- 迁移与协议 3 的核心必须一起上线：旧核心不认识 `extra_protocols`，会把搬走的适配协议当成“被 `protocols` 关闭”。所以不要在旧核心还在跑的时候单独执行 0130。

## 三、升级后核验

1. 备份行数等于三个类型的账号数：

   ```sql
   SELECT (SELECT count(*) FROM accounts_protocols_backup_0130) AS backed_up,
          (SELECT count(*) FROM accounts WHERE (plugin_key, type) IN
              (('codex','codex_oauth'), ('codex','codex_device'), ('azure_openai','azure_deployment'))) AS accounts;
   ```

2. 抽查预检 CSV 的 `moved` 行：账号的 `extra_protocols`、`protocols` 与 `extra_protocols_after`、`protocols_after` 一致。

   ```sql
   SELECT id, name, protocols, extra_protocols FROM accounts WHERE id IN (<预检里的若干 account_id>);
   ```

3. 还没处理的空条目（与预检的 `emptied_entry` 对应，处理完应为空）：

   ```sql
   SELECT a.id, a.name, e -> 'models' AS models
     FROM accounts a, jsonb_array_elements(a.model_protocols) e
    WHERE a.deleted_at IS NULL AND e -> 'protocols' = '[]';
   ```

4. 冒烟（§K.6 第 9 步）里与本迁移有关的：一个存量 codex 账号的 chat 与生图、一个存量 `azure_deployment` 账号的 responses 照常回答；一个 `protocols` 里原来没有 chat 的 codex 账号，chat 仍然不调度到它。

## 四、回滚

回滚**只保证恢复到升级前的状态**。升级后新勾选的额外开放协议、新的转换器选择、在这些账号上新改的 `protocols` 与 `model_protocols` 都不保留。

1. 停掉新核心（全部节点）。
2. 执行回滚脚本（一个事务；在从没跑过 0130 的库上会因为没有备份表而整体失败，不改任何东西）：

   ```sh
   psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 -f next/deploy/rollback/extra-protocols-rollback.sql
   ```

   它做四件事：
   - 把备份表里每个账号的 `protocols`、`model_protocols` 恢复成迁移时的值；
   - 把所有账号的 `extra_protocols` 清空（升级前没有勾选，旧核心也不读这一列）；
   - 删掉备份表；
   - 删掉 0130 的迁移记录，下次升级会在恢复后的账号上重新执行 0130。
3. 恢复旧核心镜像与旧版本插件，启动。列 `extra_protocols` 和 0129、0131 的表与列留在库里，旧核心忽略它们；0128、0129、0131 的迁移记录也留着，旧核心的迁移器不管它不认识的记录。

回滚后要人工看的：

- **升级后新建的账号**不在备份表里，脚本不动它们的 `protocols`。旧核心按老规则读：这三个类型的新账号 `protocols` 为 NULL 时适配协议全部开放；`protocols` 是数组时（新核心下数组里只有声明协议）适配协议全部关闭。需要的话在旧控制台里重新保存。
- 升级后在其他类型的账号上改的 `protocols`、`model_protocols` 不恢复（这两列对它们的含义升级前后一样）。
- 需要连别的数据一起退回时，用停机时的数据库备份整库恢复，不用本脚本。

## 五、回滚之后再次升级

回滚脚本删了 0130 的记录和备份表，所以再次升级时 0130 会重新执行：重新备份、重新搬。回滚期间在旧核心里对账号做的修改会被正确带上。升级前重跑第一节的预检。

没有执行回滚脚本、只是换回旧镜像又换回新镜像的，0130 不会重跑，账号保持第一次迁移后的值；这期间旧核心会把搬走的适配协议当成关闭（`protocols` 为数组的账号）或照常开放（`protocols` 为 NULL 的账号），所以换回旧镜像时一定要执行回滚脚本。
