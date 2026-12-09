# e2e 测试插件

协议转换设计 #25 §PA.5 的两个最小插件，给回答管线（T7）和插件转换器（T8）的 e2e 用例用，也是插件开发文档里两种骨架的出处。每个插件是本模块的一个 `package main`，带自己的 `manifest.json` 和测试；e2e 用例用 `Env.TestPluginPackage(name, key, platforms...)`（`../testplugins.go`）编译、打包、签名。

| 目录 | 是什么 | 怎么用 |
|---|---|---|
| `answerlines/` | 负责回答的账号插件（`answer: "plugin"`）。账号类型 `lines` 挂在内置 `openai` 平台的 `chat_completions` 端点；上游地址是账号设置 `base_url` 加 `/lines`，按行返回 JSON（自定义分帧），插件在 `Answer` 里转成 Chat Completions 的流式或非流式回答 | 用例起一个按行回答的假上游，建 `lines` 账号（`settings.base_url` 指向假上游，`credentials.api_key` 任意），向 `/v1/chat/completions` 发请求 |
| `talk/` | 纯转换器插件。声明平台 `talk` 和端点 `POST /talk/v1/say`（协议 `talk.say`），提供该协议的入站、出站两侧转换器 | 装上后在一个 OpenAI（或其他有转换器的协议）账号上把 `talk.say` 勾进额外开放协议，向 `/talk/v1/say` 发请求 |

上游分帧和 `talk.say` 的格式写在各自 `main.go` 的包注释里。

## 本地测试

```sh
cd next/e2e && go test ./testplugins/...
```

- `answerlines`：清单过核心安装时的校验；`conformance.Run` 的全部规则，含"负责回答"的第 13 到 20 条。
- `talk`：清单校验；`irtest.RunInbound`、`irtest.RunOutbound`（互为对端，golden 在 `testdata/golden`，`IRTEST_UPDATE=1` 重写）；经 `ConverterService` 的一次往返。

这些测试不需要部署环境。CI 对 `next/e2e` 只做编译检查（不跑测试），所以改了这两个插件或它们依赖的 SDK 后要在本地跑一遍。
