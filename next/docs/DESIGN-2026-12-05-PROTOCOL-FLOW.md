# 账号协议配置改成流程图（2026-12-05）

用户要求（讨论串“重新设计协议矩阵界面”，2026-12-05）：账号编辑里的协议矩阵太大；原生协议默认纯透传、默认全开；要开协议转换才配置；界面要简洁优雅；“用类似流程图的方式：出口几个协议，哪些能经通用协议转过来，a → b → c，c 上面配置支持的模型”；JSON 也按这个结构写。本文取代 [DESIGN-2026-11-17-PROTOCOL-BINDING.md](DESIGN-2026-11-17-PROTOCOL-BINDING.md) §5.1 与 CONTRACTS §110.9 里账号编辑器三张卡（声明协议 / 额外开放协议 / 模型的协议限定）的界面部分。**存储与后端判定不变**：仍是 `protocols`、`extra_protocols`、`model_protocols` 三个字段，规则见 CONTRACTS §110.2–§110.6。

## 1. 术语

| 界面用词 | 含义 | 对应 |
|---|---|---|
| 出口 | 账号类型自己声明的协议（原生），请求从它发往上游 | `declared_protocols`、`protocols` |
| 入口 | 客户端调用的协议 | 出口本身（透传）或 `selectable_protocols` 里的一项 |
| 透传 | 入口就是出口，原样转发 | — |
| 通用协议 | 网关的转换中间层：入口先转成它，再转成出口 | 转换器的 inbound / outbound 两侧 |
| 协议转换 | 入口经通用协议转成出口（同平台的也算） | `extra_protocols`、`model_protocols` 里的非原生协议 |

用户 11-21 定的叫法（原生 = 协议绑定，客户端协议转上游协议 = 协议转换）保持不变。

## 2. 界面

账号编辑器“协议与模型”分区，卡片顺序：模型列表 → 模型映射 → **协议**（一张卡）。卡片右上角切换“可视化 / JSON”。

### 2.1 桌面（≥ sm）

每个出口一块，从左到右五列（`flowLayout.ts` 的 `FLOW_COLUMNS`）：入口 · 连线 · 通用协议 · 连线 · 出口。卡片顶部一行列头“入口 · 客户端调用 / 通用协议 / 出口 · 发往上游”。

```
入口 · 客户端调用                         通用协议          出口 · 发往上游
[✓ Responses                    ]──── 透传 ─────────╮
[✓ OpenAI Chat Completions 良好 插件建议]─╮           ╰──┐ ┌───────────────┐
[✓ OpenAI Images 生成+编辑 良好 插件建议]─┤             ├─│✓ Responses     │
[  OpenAI Responses (WebSocket) …]╌╌┤  ( 通用协议 )──┘ │出口  所有模型 ▾│
[✓ Anthropic Messages 一般      ]──┤                    └───────────────┘
[✓ Gemini generateContent 一般  ]──┤
[  Acme 对话 一般 第三方         ]╌╌╯
```

- 第一行入口就是出口本身，直线经“透传”连到出口；其余入口是能转成这个出口的协议（`selectable_protocols` 里 `target_protocol` 属于这个出口），连到中间的“通用协议”节点，再连到出口。只列有转换器的协议（服务端只给这些）。
- 入口节点：勾选框 + 名称 + 转换等级 + “插件建议” / “第三方”徽标；有损说明放在节点的悬停提示里。勾上 = 开放，连线实线高亮；没勾 = 灰色虚线。
- 出口节点：勾选框 + 名称 + “出口” + 模型按钮（“所有模型 ▾” / “N 个模型 ▾”）。点开在块下方展开模型面板：所有模型 / 指定模型，指定时用账号模型列表的标签选（模型列表为空时手输）。
- 一个出口下只有透传一行时不画通用协议节点。
- 合并显示：Gemini `generate` + `stream_generate`、OpenAI `images` + `images_edit`（标“生成 + 编辑”）各合成一个节点，一起勾，存储仍是两个 id（`protocolBinding.ts` 的 `MERGED`）。核心是否合成一个协议另议（`/mnt/project-files/protocol-merge/核心合并方案.md`），不在本次范围。
- 入口的目标协议不是任何出口（服务端数据异常，正常不会出现）的，在所有块下面单独列出，只能勾选或取消。
- 原有提示保留：`protocols` 里类型已不声明的协议、已勾选但没有转换器的协议（stale），各一条警告，只能移除；`bindingIssues` 的检查结果与服务端字段错误显示在卡片底部。

### 2.2 手机（< sm）

同一块改成竖排：入口节点逐个排列 → 一行“↓ 通用协议 ↓”（只有透传时写“↓ 透传 ↓”）→ 出口节点（“出口 · 名称 + 模型按钮”）。不画连线。副标题不写“左边 / 右边”。

## 3. 交互与存储的对应

每个协议的状态是 关闭 / 指定模型 / 所有模型（`protocolScope.ts` 的 `Scope`），由三字段推出、写回三字段，规则沿用 v7 已实现的 `withScope`、`withServedModels`：

1. **出口勾选**：关 → 从 `protocols` 去掉，并关掉所有连到它的入口；开 → 加回（全开存 `null`），模型为所有模型。
2. **出口模型**：指定模型时，出口和**所有已勾选的、连到它的入口**一起改成这组模型（`setExitModels`）；改回所有模型同理（`setExit`）。原生出口指定模型时写 `"*"` 条目（其余模型的协议里去掉它）。
3. **入口勾选**：勾上后跟随出口的模型（出口是所有模型就进 `extra_protocols`；出口指定了模型就按这组模型写进 `model_protocols`）；取消就从两处都去掉。
4. **唯一出口不能指定模型**：除这个出口外没有别的出口开着时（类型只有一个出口，或其他出口都关了），指定模型会让其余模型一个协议都没有（`"*"` 条目协议为空，后端报 `required`）。这时模型面板里“指定模型”不可选，提示“这是账号唯一的出口，要限定模型请直接改上面的模型列表”。旧数据已经是“指定模型”的照常显示，可以改回所有模型。
5. **旧数据**：入口的模型和出口不同（按模型单独开过转换）时照实显示——入口节点仍勾着；出口按钮显示出口自己的模型数。JSON 里这个入口写成带 `models` 的对象（§4）。
6. 与默认相同的模型条目自动清掉，关闭协议时把它从条目里一并去掉（`pruned`、`scopedRules`）。

## 4. JSON 视图

按出口写，和图一一对应；保存时换算成三字段（`flowJSON.ts`：`toFlow` / `parseFlow` / `fromFlow`）。

```json
{
  "openai.responses": {
    "models": "*",
    "from": ["openai.chat", "openai.images", "anthropic.messages", "gemini.generate"]
  }
}
```

- 键是出口协议（合并节点用第一个 id），没写的出口即关闭；`models` 是 `"*"` 或模型数组；`from` 是经通用协议转过来的入口，可省略。
- 入口要用和出口不同的模型时写对象：`{"protocol": "anthropic.messages", "models": ["claude-sonnet-4-5"]}`。入口对象的 `models` 也可以是 `"*"`（出口只给部分模型、入口给所有模型）。
- 出口关了、却仍有入口转进来（旧数据或批量编辑留下的）时，出口写 `"models": []`；解析时空数组即关闭出口。
- 未知字段（如拼错的 `form`）、模型数组里的 `"*"` 都报格式错误；入口挂错出口时报这个入口不认识。
- 只切换视图、没改文本时不回写状态，避免把旧数据按流程图规范化。
- 键或入口不认识时报“不认识的协议：x”；结构不对报格式错误；解析失败的文本保留给用户改，期间可视化的改动不覆盖它（沿用 `useProtocolEdit` 的行为）。
- 三字段里界面不显示的 id（类型已不声明的原生协议、没有转换器的 stale 勾选）在 JSON 往返时原样保留，由可视化里的警告项移除。
- 批量编辑不受影响，仍用原来的三张卡组件（`OwnProtocolsField`、`ExtraProtocolChoices`、`ModelProtocolList`）。

## 5. 后端改动（只加字段）

- `GET /account-types` 的 `declared_protocols[]` 加 `domain`（`core.ProtocolDomain`：chat、images、embeddings、count_tokens、other），与 `selectable_protocols[].domain` 同义。控制台目前用它在测试与后续视图里区分同类转换与跨类能力；不影响判定。CONTRACTS §110.7 / §121 同步。

## 6. 不做

- 不改三字段的存储和后端判定，不加迁移。
- 不在核心把 images / images_edit、generate / stream_generate 合成一个协议（另开讨论）。
- 不按模型类型（图片 / 文本）自动分流：交给上游识别。

## 7. 任务拆分

| # | 任务 | 文件 | 依赖 |
|---|---|---|---|
| T1 | JSON 视图：`flowJSON.ts` 收尾与单测；`useProtocolEdit` 接入（已接，补测试）；删除旧的 `bindingJSON` / `parseBinding` 及其测试；旧 i18n `rules.jsonHint` / `rules.jsonProblems` 没人用就删 | `protocols/flowJSON.ts`、`flowJSON.spec.ts`、`useProtocolEdit.ts`、`useProtocolEdit.spec.ts`、`protocolBinding.ts`、`protocolBinding.spec.ts` | — |
| T2 | 流程图组件：§3.4 唯一出口规则（`useProtocolScope`）；孤儿入口改用 `FlowEntry` 列出，删掉 `ProtocolRow.vue`，`ConversionNotes.vue` 没人用就删；手机布局收尾（名字截断、徽标在窄屏只留等级）；组件测试（`ProtocolFlow`、`FlowEntry`、`ModelScopePanel`、`ProtocolsCard`）与 `useProtocolScope` 单测 | `protocols/*.vue`、`useProtocolScope.ts`、对应 spec | — |
| T3 | 编辑器集成测试与 e2e：重写 `AccountEditor.controls.spec.ts` 里协议相关部分（引用已删组件）；`e2e/phone-layout.test.mjs` 的 `extra-protocols` 改成新 testid | `views/accounts/AccountEditor.controls.spec.ts`、`e2e/phone-layout.test.mjs` | T2 的 testid |
| T4 | 文档：CONTRACTS §110.9 改写账号编辑器部分、§110.7/§121 记 `declared_protocols[].domain`；DESIGN-2026-11-17 §5.1 开头加“已由本文取代”；CHANGELOG 未发布一节 | `next/docs/CONTRACTS.md`、`DESIGN-2026-11-17-PROTOCOL-BINDING.md`、`CHANGELOG.md` | — |
| T5 | 清理：账号编辑器不再用的导出（`protocolBinding.ts` 的 `matrixModels` 等）、i18n 键（`accounts.protocols.scope.converted/convertTo/served/passthrough` 等）、`fixtures.ts` 的无用参数；控制台其他地方“本平台协议 / 适配”字样按 §1 术语改 | `protocols/`、`i18n/locales/*/accounts.ts`、`protocols.ts`、`prices.ts` | T1、T2 |
| T6 | 审查与修复：按“抽象 复用 解耦 低嵌套 简洁 低侵入”、函数 ≤ 30 行、文件 ≤ 500 行审全部改动；`npm run typecheck`、`npm test`、`npm run lint`；服务端 `go test ./internal/account` | 全部 | T1–T5 |

## 8. 验收

- codex 账号：一个出口 Responses；Chat、Images（生成 + 编辑）、Anthropic、Gemini 等经通用协议连入，勾上即开，默认所有模型；JSON 视图如 §4 示例。
- openai 账号：多个出口各一块；Images 一个节点；给 Images 出口指定 gpt-image-2 后，JSON 写成 `"openai.images": {"models": ["gpt-image-2"]}`，三字段里出现 `"*"` 条目。
- 唯一出口时“指定模型”不可选并有提示。
- 桌面、暗色、手机截图（`/mnt/project-files/protocol-matrix-ui/v8-流程图/` 之后的版本）。
- typecheck、test、lint 全过；`AccountEditor.controls.spec.ts` 恢复通过。
