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
[  Responses               透传 ]───────────────────╮
[✓ OpenAI Chat … 良好 插件建议 所有模型 ⌄]─╮         ╰──┐ ┌───────────────┐
[✓ OpenAI Images … 良好 插件建议 1 个模型 ⌄]─┤           ├─│✓ Responses     │
[  OpenAI Responses (WebSocket) …]╌╌┤  ( 通用协议 )──┘ │出口  所有模型 ⌄│
[✓ Anthropic Messages 一般      ]──┤                    └───────────────┘
[✓ Gemini generateContent 一般  ]──┤
[  Acme 对话 一般 第三方         ]╌╌╯
```

- 第一行入口就是出口本身，直线连到出口；这一行只写名称和“透传”，不放勾选框（出口的开关只在出口节点上，一个出口只有一个勾选框）。其余入口是能转成这个出口的协议（`selectable_protocols` 里 `target_protocol` 属于这个出口），连到中间的“通用协议”节点，再连到出口。只列有转换器的协议（服务端只给这些）。
- 经转换的入口节点：勾选框 + 名称 + 转换等级 + “插件建议” / “第三方”徽标，勾上后最右边是模型按钮（与出口的同一个组件 `ModelsButton.vue`：“所有模型” / “N 个模型”，`aria-expanded`、`aria-controls`），点开在这个入口下方展开它的模型面板（下方的行和连线按面板高度下移：`flowGeometry` 的 `panel`，高度由 `usePanelHeight` 量出、随面板尺寸变化，观察对象跟着当前打开的面板换（v-for 的模板引用列表由 Vue 原地增删，所以用深层 `ref`），卸载时断开观察）；面板是出口用的同一个 `ModelScopePanel`（`entry`），两项是“跟随出口 / 指定模型”，规则见 §3.7。透传行和孤儿入口没有模型按钮。**整张卡同一时间只开一个模型面板**，出口的和入口的共用一个打开状态（`useProtocolScope` 的 `panelOpen` / `setPanelOpen`，键为 `exit:<协议>` / `entry:<协议>`），点开另一个（不论在哪个出口块、是出口还是入口）先前那个就关上；协议被关闭（取消勾选、随出口关闭、与出口模型交集为空、JSON 读回、恢复插件建议，不论怎么关的）时它的面板一并关上，再勾上不会自动弹出（`useModelPanel` 一处看着打开的那一列）。有损说明是节点的提示框（`@sub2api/ui` 的 `STooltip`：悬停、键盘聚焦显示，手机上点按节点空白处显示）。名称过长在节点自己的标签里截断（勾选框用 `SCheckbox bare`，不依赖它的内部结构）。勾上 = 开放，连线实线高亮；没勾 = 灰色虚线。
- 出口节点（`FlowExit.vue`）：勾选框 + 名称，下一行小号副标签“出口” + 模型按钮（“所有模型” / “N 个模型”，后面是下拉图标；`aria-expanded`，展开时 `aria-controls` 指向面板）。点开在块下方展开模型面板：所有模型 / 指定模型，指定时用账号模型列表的标签选（模型列表为空时手输；有映射的模型在标签的提示框里写出映射目标）。
- 新建账号按插件建议预先勾选时，卡片顶部提示“已按插件建议预先勾选 N 项，可以修改”（`useProtocolEdit.prefilled`）；勾选的额外开放协议与插件建议不同时（`extraDiffers`，已有账号也算）显示“恢复插件建议”按钮（`resetExtraToSuggested`）。
- 连线由 `flowLayout.ts` 算（`flowGeometry`、`linkDrawing`：行高、通用协议与出口的位置、每条连线的曲线），`FlowLinks.vue` 画一列；列宽、行高都在 `flowLayout.ts`，组件里不写数字。连线从连线列的左边缘出发，入口列的网格只有一列 `minmax(0,1fr)`（`FLOW_ENTRIES`），节点再长也只截断名称，不会撑出入口列压到连线上（原来入口列里的网格列按内容最小宽度撑开，窄一些的宽度下节点伸进连线列，连线划过“透传”和徽标）。
- 一个出口下只有透传一行时不画通用协议节点。
- 一个协议一个节点。2026-12-05 起核心已把 `gemini.stream_generate` 并入 `gemini.generate`、`openai.images_edit` 并入 `openai.images`（CONTRACTS §156），界面原来合成节点的做法（`MERGED`）已删除；有多个端点的协议在节点上显示“N 个端点”。
- 入口的目标协议不是任何出口（服务端数据异常，正常不会出现）的，在所有块下面单独列出，只能勾选或取消。
- 原有提示保留：`protocols` 里类型已不声明的协议、已勾选但没有转换器的协议（stale），各一条警告，只能移除；`bindingIssues` 的检查结果与服务端字段错误显示在卡片底部。

### 2.2 手机（< sm）

同一块改成竖排，节点与桌面是同一份 DOM，只用 CSS 换排布：透传一行在最上 → 经转换的入口成一组（左侧一条竖线，与透传行分开；勾上的入口的模型按钮在节点里单独一行、靠右，面板展开在节点下方）→ 组后一行“↓ 通用协议”（向下箭头图标）（只有透传时没有这一行）→ 出口节点（勾选框 + 名称，下一行小号“出口”和模型按钮，与桌面一致）。不画连线。副标题不写“左边 / 右边”。

## 3. 交互与存储的对应

每个协议的状态是 关闭 / 指定模型 / 所有模型（`protocolScope.ts` 的 `Scope`），由三字段推出、写回三字段，规则沿用 v7 已实现的 `withScope`、`withServedModels`：

1. **出口勾选**：关 → 从 `protocols` 去掉，并关掉所有连到它的入口；开 → 加回（全开存 `null`），模型为所有模型。
2. **出口模型**：指定模型时，出口和**跟随它的已勾选入口**一起改成这组模型（`setExitModels`）；改回所有模型同理（`setExit`）。单独指定过模型的入口按 §3.7 处理。原生出口指定模型时写 `"*"` 条目（其余模型的协议里去掉它）。
3. **入口勾选**：勾上后默认跟随出口的模型（出口是所有模型就进 `extra_protocols`；出口指定了模型就按这组模型写进 `model_protocols`）；取消就从两处都去掉。入口也可以在自己的模型面板里单独指定模型（§3.7）。
4. **唯一出口不能指定模型**：除这个出口外没有别的出口开着时（类型只有一个出口，或其他出口都关了），指定模型会让其余模型一个协议都没有（`"*"` 条目协议为空，后端报 `required`）。这时模型面板里“指定模型”不可选，提示“这是账号唯一的出口，要限定模型请直接改上面的模型列表”。关掉另一个出口、剩下的唯一出口原来是“指定模型”时，它和跟随它的入口自动回到所有模型（`useProtocolScope.setExit`，`protocolScope.limitedOnlyExit`）。JSON 里给唯一开着的出口指定模型报“只剩一个出口时不能指定模型，请改账号的模型列表”（`onlyExit`）。旧数据已经是“指定模型”的照常显示，可视化和 JSON 里都还能改它的模型或改回所有模型，不报错。
5. **入口的模型与出口不同**（在入口面板里指定的，或按模型单独开过转换的旧数据）：入口节点勾着，入口的模型按钮显示它自己的模型数（“N 个模型”；入口是所有模型、出口只给部分模型的旧数据显示“所有模型”），出口按钮显示出口自己的模型数。与出口相同就是跟随，入口按钮和出口按钮文案一样。JSON 里每个入口都写出自己的模型（§4，所有模型写 `["*"]`），与出口相同即跟随。
6. 与默认相同的模型条目自动清掉，关闭协议时把它从条目里一并去掉（`pruned`、`scopedRules`）。
7. **入口单独选模型**（2026-12-06，用户的例子：图片 → Responses 只给 gpt-image-2）：
   - 入口面板两项：“跟随出口”（默认）/“指定模型”。选“指定模型”只改这个入口，从它现在服务的模型开始（`pinEntry`），用标签选；能选的模型是出口服务的模型，出口是所有模型时是账号的模型列表（`entryChoices`；列表为空时手输）；面板的标签另外加上这个协议当前服务、却不在可选列表里的模型（旧数据，例如只在规则里出现的模型），能看到、能取消，出口面板同样处理（`ModelScopePanel` 的 `chips`）。入口现在不服务列表里的任何模型（账号模型列表为空、出口是所有模型）时，选“指定模型”不改数据，只切到手输状态，输入第一个模型才写入（`pinEntry`、`setEntryModels`）：未选模型前不写数据，JSON 不变（入口仍按出口写），入口的模型按钮显示“指定模型”（`useProtocolScope.choosing`），不会出现勾着却“0 个模型”、保存时悄悄关掉的状态。选回“跟随出口”就恢复成出口的模型（`tickEntry(c, true)`）。
   - 跟随与否看模型是否与出口相同（`protocolScope.sameModels`，与 JSON 读回时判断跟随同一判断）；表单打开期间选过“指定模型”的入口即使模型恰好与出口相同也算单独指定（`useEntryScope` 的 `pinned`，不保存，重新打开按模型判断）。
   - 入口的模型全部取消即关闭这个入口（与 JSON 里不写这个入口一致：JSON 不允许入口的空模型数组）。
   - **出口改模型时**（`setExitModels`，`setExit` 改成所有模型或指定模型）：跟随出口的入口一起改成出口的新模型；单独指定过模型的入口取它的模型与出口新模型的交集，**交集为空就关闭这个入口**（`protocolScope.entryAfterExit`；出口改成所有模型时交集就是入口自己的模型，不变；入口是所有模型时交集就是出口的新模型）。出口关闭时所有入口一起关（§3.1，不变）。
   - 唯一出口不能指定模型（§3.4）不变；但入口单独指定模型在唯一出口下也允许：出口仍服务所有模型，其余模型照样有协议。存成按模型的条目（例：`{"models": ["gpt-image-2"], "protocols": ["openai.responses", "openai.chat", "openai.images"]}`，没有 `"*"` 条目），后端校验接受（CONTRACTS §110.6；`account/protocols_entry_test.go` 的 `TestCheckProtocolsOnlyExitEntryModels`）。
   - 保存仍是三字段，走 `withScope`、`withServedModels`。

## 4. JSON 视图

按出口写，和图一一对应；保存时换算成三字段（`flowJSON.ts`：`toFlow` / `parseFlow` / `fromFlow`）。

```json
{
  "openai.responses": {
    "models": ["*"],
    "from": {"openai.chat": ["*"], "openai.images": ["gpt-image-2"], "anthropic.messages": ["*"]}
  }
}
```

（2026-12-06 起 `from` 是对象，模型一律写数组；原来的 `from` 数组写法（混用字符串和 `{"protocol", "models"}` 对象）和字符串 `"*"` 都不再接受。）

- 键是出口协议（合并节点用第一个 id），没写的出口即关闭；`models` 一律是数组：所有模型写 `["*"]`，否则是模型名。`"*"` 只能单独出现，不能和模型名混写，也不能重复。
- `from` 是对象“入口协议 → 模型”，列出经通用协议转过来的入口，可省略；值和出口的 `models` 写法相同，但不能是空数组。每个开着的入口都写出自己的模型：跟随出口时就写出口的模型（出口是 `["*"]` 就写 `["*"]`）；没写的入口即关闭。入口也可以是 `["*"]` 而出口只给部分模型（旧数据）。
- 读回时入口模型与出口相同即跟随出口，不同即单独指定（`protocolScope.sameModels`，与流程图同一判断）；存储仍是三字段。
- 出口开着、但不服务模型列表里的任何模型时写 `"models": []`。
- 出口关了、却仍有入口转进来（旧数据或批量编辑留下的）时，出口不写 `models`，`from` 照写各入口的模型；解析时没有 `models` 的出口即关闭（这时 `from` 必须非空）。
- 未知字段（如拼错的 `form`）、字符串 `"*"`（旧写法）、`"*"` 与模型名混写或重复、重复的模型、入口的空模型数组（不写这个入口即关闭）、`from` 写成数组（旧写法）都报格式错误；入口挂错出口时报这个入口不认识。
- 排版：文档和每个出口展开，`models` 数组和 `from` 对象放得下（一行连行尾逗号不超过 100 列）时写一行，否则一项一行。
- 只切换视图、没改文本时不回写状态，避免把旧数据按流程图规范化；读回时只改文本里模型变了的那些协议，其余（界面不显示的 id、模型列表以外的模型条目）保持原样。
- 给唯一开着的出口指定模型报 `onlyExit`（§3.4）。
- 键或入口不认识时报“不认识的协议：x”；结构不对报格式错误；解析失败的文本保留给用户改，期间可视化的改动不覆盖它（沿用 `useProtocolEdit` 的行为）。
- 三字段里界面不显示的 id（类型已不声明的原生协议、没有转换器的 stale 勾选）在 JSON 往返时原样保留，由可视化里的警告项移除。
- 批量编辑不受影响，仍用原来的三张卡组件（`OwnProtocolsField`、`ExtraProtocolChoices`、`ModelProtocolList`）。

## 5. 后端改动

无后端改动。（早先给 `declared_protocols[]` 加的 `domain` 控制台没有用到，已删除。）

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
| T4 | 文档：CONTRACTS §110.9 改写账号编辑器部分；DESIGN-2026-11-17 §5.1 开头加“已由本文取代”；CHANGELOG 未发布一节 | `next/docs/CONTRACTS.md`、`DESIGN-2026-11-17-PROTOCOL-BINDING.md`、`CHANGELOG.md` | — |
| T5 | 清理：账号编辑器不再用的导出（`protocolBinding.ts` 的 `matrixModels` 等）、i18n 键（`accounts.protocols.scope.converted/convertTo/served/passthrough` 等）、`fixtures.ts` 的无用参数；控制台其他地方“本平台协议 / 适配”字样按 §1 术语改 | `protocols/`、`i18n/locales/*/accounts.ts`、`protocols.ts`、`prices.ts` | T1、T2 |
| T6 | 审查与修复：按“抽象 复用 解耦 低嵌套 简洁 低侵入”、函数 ≤ 30 行、文件 ≤ 500 行审全部改动；`npm run typecheck`、`npm test`、`npm run lint`；服务端 `go test ./internal/account` | 全部 | T1–T5 |

## 8. 验收

- codex 账号：一个出口 Responses；Chat、Images（生成 + 编辑）、Anthropic、Gemini 等经通用协议连入，勾上即开，默认所有模型；JSON 视图如 §4 示例。
- openai 账号：多个出口各一块；Images 一个节点；给 Images 出口指定 gpt-image-2 后，JSON 写成 `"openai.images": {"models": ["gpt-image-2"]}`，三字段里出现 `"*"` 条目。
- 唯一出口时“指定模型”不可选并有提示。
- 桌面、暗色、手机截图（`/mnt/project-files/protocol-matrix-ui/v8-流程图/` 之后的版本）。
- typecheck、test、lint 全过；`AccountEditor.controls.spec.ts` 恢复通过。
