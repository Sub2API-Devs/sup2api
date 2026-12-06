# 一个协议多个端点（2026-12-05，所有者定：“一个协议有多个端点，正确处理为一个协议”；协议 4 全部插件同版）

> 已实现，权威描述见 CONTRACTS §156。本文是开发期的说明，下文已按实现改正：形式转换不经转换注册表（§2）；迁移改的是 `plugin_versions.converter_choices` 列（§5）。

`openai.images_edit` 并入 `openai.images`，`gemini.stream_generate` 并入 `gemini.generate`，协议 13 → 11。协议是管理员配置、计费统计、转换器选择的单位；端点是解析请求、发上游、写回答的单位。实现后整理进 CONTRACTS §156，本文只作开发期的说明。

## 1. 平台定义（T0，已完成）

- `sdk/platforms`：`stream_generate_content(_v1)` 的协议改为 `gemini.generate`，`images_edits` 改为 `openai.images`；端点 id 全部不变（插件清单本来就按端点 id 声明 `platforms[].endpoints`）。
- `manifest.Endpoint.FormOf`：本端点与所指端点请求相同、只差回答形式（`request.stream` 一真一假），核心可以用其中一个服务另一个（形式转换）。只有两个 Gemini 流式端点写了（指向同版本的 generate 端点）。没写的同协议端点互不顶替：生图与改图不互换，v1 与 v1beta 不互换。
- `Platform.Endpoint(id)`、`Platform.FormPartner(e)`（双向）、`Platform.FormOfProblem(e)`（清单检查用）；`platforms.Endpoint(platformID, endpointID)` 查内置平台。
- 清单检查删掉 `formSibling` 副本；旧协议 id 已不在任何平台里，清单再写就按未知协议报错，不另写改名提示。
- 契约：`RequestMeta.upstream_endpoint`（16）= 请求发往上游的平台端点 id；`BuildTestRequestRequest.endpoints`（4）与 `protocols` 一一对应，是每个候选协议要测的端点。
- 插件协议 `ProtocolVersion` 3 → 4，`FirstCoreVersion` 0.3.0；`HostAPIVersion` 不变（11）。

## 2. 上游端点由核心决定（T1）

一个函数决定上游端点，输入账号类型绑定、客户端端点、上游协议、是否流式：

1. 不转换（上游协议 = 客户端协议）：类型声明了客户端端点就用它；否则类型声明了它的 `FormPartner` 就用那个（形式转换）；都没有则这个类型不服务这个端点。
2. 协议转换：在类型声明的上游协议端点里，取 `request.stream` 与请求流式一致的；Gemini 版本照旧取 v1beta（非 Gemini 客户端）；没有一致形式的取另一形式，再做形式转换。实现是打分（`core.UpstreamEndpoint`）：形式一致 4 分、经配对改形式 2 分，同平台且 API 版本与客户端相同加 1 分，同分取平台里排在前面的。

这个值写进 `RequestMeta.upstream_endpoint`（Execute、ExecuteStream、Classify 等所有带账号的调用，`gateway.attempt` 钩子也带）和 `convert.Options.UpstreamEndpoint`（现在漏赋值，`convert_policy.go`）。

路由改成端点级：新增“类型服务这个端点”= 声明了它或声明了它的 `FormPartner`。网关路由一律用它；按协议的 `DeclaresProtocol` 只留给管理员配置与列表展示。删掉 `core.FormSibling`；形式转换是网关在同一协议内按 `formOf` 走的原生路由（`core.ServesEndpoint`、`routing.go` 的 `addNativeRoute`、`formfit.go`），**不经转换注册表**：`convert/form.go`、`formConverter`、`Registry.Form`、`Conversion.Form` / `Kind` 删除，`/protocols/matrix` 没有形式格（`MatrixCell.kind` 删除）；使用记录 trace 与账号类型端点视图仍记 `kind: form`。`addConvertedRoute` 与 `forward.go` 按端点与上游端点的回答形式判断。只声明生图端点的类型收到改图请求不算原生服务，有“图片 → Responses”转换的仍经转换服务；是否 cross 由 `core.CrossProtocol` 按协议判断：类型声明了 `openai.images` 的不算，由开放了它的账号服务，codex 没声明，要账号在 `extra_protocols` 里开放。

账号测试（`account/testreq.go`，CONTRACTS §122）：`test` 标记按端点算，不再“同一协议任一端点这样标就算”。候选协议取类型声明的、可测的第一个端点，写进 `endpoints[i]`；`openai.images` 测 `images_generations`（explicit），`images_edits`（never）永不选；Gemini 类型只声明流式端点时测流式端点。

## 3. 转换层（T2）

- `sdk/irconv/canon`：删 `ProtocolGeminiStream`；`gemini.generate` 的流式由端点决定（解析时看 `ParseInput.EndpointID` 对应端点的 `request.stream`，构造时看上游端点 `BuildOptions.EndpointID`，没有端点时看请求自己的 `Stream`）。`openai.images` 一条，解析按端点选生图或改图（`req_images.go`），写回答按端点选事件前缀（`image_generation.` / `image_edit.`）。
- `server/internal/gateway/convert`：两个图片 Legacy 合成一个；`openai_images_responses.go` 的改图判断按客户端端点；`hints.go`、`canon/wire.go` 跟着改；`form.go` 最终删除（形式转换不经注册表，见 §2）。
- 用量规则（`server/internal/usagerules`）按协议的、对生图改图会套错的改为按端点。
- golden：`*~gemini.stream_generate/<用例>` 并进 `*~gemini.generate/<用例>_stream`，`case.json` 加 `client_endpoint`、`upstream_endpoint`；`sdk/irconv/irtest/testdata/builtin/gemini.stream_generate` 同样并入；`server/cmd/convert-record` 按端点录制。

## 4. 插件（T3）

- `sdk/pluginsdk/standard`：`Request` 加 `Endpoint`（上游端点 id，取 `meta.upstream_endpoint`，测试时取 `endpoints[i]`）；`Route` 仍按协议为键，路径函数读 `r.Endpoint`；`Test` 按协议匹配。
- `providers/gemini`：一个 `gemini.generate` 路由，按端点（流式端点 → `:streamGenerateContent?alt=sse`）选方法（`GenerateMethod(endpoint, stream)`，没有端点时按请求的流式）；`Version(meta)` 改从上游端点路径前缀取，不再看客户端协议猜（行为相同：转换来的走 v1beta）；只留一个测试（端点决定流式）。删 `ProtocolStreamGenerate`。
- `providers/openai`：`openai.images` 路由按端点选 `/v1/images/generations` 或 `/v1/images/edits`（`ImagesPath` 取内置端点的路径，端点 id 常量在 `sdk/platforms`）；删 `ProtocolImagesEdit`。
- vertex（按端点选流式方法，版本规则照 CONTRACTS §134.2 不变）、codex（`plugin.go`、`upstream.go`、`context_inject.go`，清单 `suggestedProtocols` / `conversionOptions` 两条合一）、grok_build（改图路由按端点）、moderation（`extract.go` 去掉旧 id，改图正文按端点）。
- 16 个插件全部升 minor、`hostCompat` 改 `>=0.3.0 <0.4.0`，测试里写死的 hostCompat 跟着改。

## 5. 迁移 0132（T4）

- 旧 id 换新 id、数组去重保序：`accounts.protocols`、`extra_protocols`、`model_protocols`（规则里的协议数组）、`last_test_protocol`；`settings` 的 `failure_policy`、`failure_policy_history` 与粘性规则里的协议列表；`async_tasks.protocol`、`task_submission_receipts.protocol`。之后按插件启用版本的清单，从 `extra_protocols` 去掉类型自己声明的合并协议，`protocols` 不为 NULL 的账号把它追加进 `protocols`（开一个就是开两个）。
- `protocol_converter_choices`（主键 protocol, side）冲突时保留新 id 那行、删旧行；`plugin_versions.converter_choices`（jsonb 列，不是单独的表）的 `<协议>/<侧>` 键同样处理。
- 历史改写（所有者同意按建议改写，不留别名）：`usage_hourly` 按键（小时 + 各维度，没有主键约束）合并累加，`usage_logs` 直接改写 `protocol`、`upstream_protocol`、`conversion.hops`（旧 id 只在 `hops` 中间一跳的行也改；`hops` 是路径，只改名不去重；期间关掉 `usage_hourly_mark_update` 触发器）。
- 只读预检 SQL（`deploy/rollback/protocol-endpoints-precheck.sql`）：各表旧 id 行数；只开了两者之一的账号，以及只写了其中一个的故障策略规则和粘性规则（合并后会同时接 / 匹配另一个端点）；改名或丢弃的转换器选择；只声明一对端点之一的账号类型。发布手册 `protocol-endpoints-release.md`。

## 6. 控制台（T5）

删 `views/accounts/protocols/protocolBinding.ts` 的 `MERGED` 临时合并；`composables/platforms.ts`、mock、i18n、测试夹具去掉旧 id；使用记录的协议筛选减少两项。

## 7. 文档（T6）

CONTRACTS 新增 §156（`upstream_endpoint`、`formOf`、端点级路由、测试端点），改写 §155（形式转换按端点）及 §110、§112.18、§118、§121、§122 里的旧 id；CONVERT-MATRIX（协议 13 → 11、golden 结构）；PLUGIN-DEVELOPMENT（按上游端点选路径）；AGENTS.md（插件协议 4）；CHANGELOG 未发布；`deploy/rollback/` 发布手册。
