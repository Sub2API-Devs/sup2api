/// <reference types="@types/node" />
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import { localizeMessage, setHost } from './host'
import messages from './messages'

const locale = ref('zh')
const useMessages = () =>
  setHost({
    i18n: { locale },
    t: (key: string) => (messages[locale.value as 'zh' | 'en'].error as Record<string, string>)[key.replace('error.', '')]
  } as unknown as PluginHost)

afterEach(() => setHost(null))

describe('localizeMessage', () => {
  it('splits messages with the same code as the Hub consoles', () => {
    // Read by path: vite serves nothing outside this project.
    const code = (path: string) => {
      const s = readFileSync(resolve(__dirname, path), 'utf8')
      return s.slice(s.indexOf('export type BilingualSide'))
    }
    const shared = code('../../../../../subhub/plugin-ui/src/bilingual.ts')
    expect(shared).toContain('export function pickBilingualClauses')
    expect(shared).toBe(code('../../../../../subhub/web-kit/src/i18n/bilingual.ts'))
  })

  // The Hub consoles test the same cases.
  // [raw backend message, Chinese, English]
  it.each([
    ['plain single-language error', 'plain single-language error', 'plain single-language error'],
    ['settings must be a JSON object / 设置必须是 JSON 对象', '设置必须是 JSON 对象', 'settings must be a JSON object'],
    // Slashes in paths, URLs and "a / b" lists are not the language separator.
    [
      'POST /v1/responses requires stream=true / /v1/responses 仅支持流式请求 (stream=true)',
      '/v1/responses 仅支持流式请求 (stream=true)',
      'POST /v1/responses requires stream=true'
    ],
    [
      'mode must be a / b, see https://x.test/a/b / 模式必须是 a / b',
      '模式必须是 a / b',
      'mode must be a / b, see https://x.test/a/b'
    ],
    ['dial https://x.test/a / b failed', 'dial https://x.test/a / b failed', 'dial https://x.test/a / b failed'],
    ['名称 / 邮箱 不能为空', '名称 / 邮箱 不能为空', '名称 / 邮箱 不能为空'],
    // Details appended after the Chinese half belong to both languages.
    [
      'token endpoint status 401 / 令牌端点返回状态 401: invalid_grant',
      '令牌端点返回状态 401: invalid_grant',
      'token endpoint status 401: invalid_grant'
    ],
    [
      'Codex Hub answered status 502 / Codex Hub 返回状态 502: usage query failed / 查询上游用量失败: EOF',
      'Codex Hub 返回状态 502: 查询上游用量失败: EOF',
      'Codex Hub answered status 502: usage query failed: EOF'
    ],
    [
      'refresh token refused; authorize the account again / 刷新令牌被拒绝，需重新授权: expired; code: x',
      '刷新令牌被拒绝，需重新授权: expired; code: x',
      'refresh token refused; authorize the account again: expired; code: x'
    ],
    [
      'refresh token refused (invalid_grant); authorize the account again / 刷新令牌被拒绝，需重新授权: token endpoint status 401 / 令牌端点返回状态 401: {"error": "invalid_grant"}',
      '刷新令牌被拒绝，需重新授权: 令牌端点返回状态 401: {"error": "invalid_grant"}',
      'refresh token refused (invalid_grant); authorize the account again: token endpoint status 401: {"error": "invalid_grant"}'
    ],
    [
      'usage endpoint status 502 / 用量接口返回状态 502: 网关错误',
      '用量接口返回状态 502: 网关错误',
      'usage endpoint status 502: 网关错误'
    ],
    [
      'model not available to this account / 账号无权使用该模型 (403)',
      '账号无权使用该模型 (403)',
      'model not available to this account (403)'
    ],
    [
      're-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）: upstream 403',
      '需要重新登录（passkey/SSO 强会话）: upstream 403',
      're-login required (passkey/SSO strong session): upstream 403'
    ],
    // fieldcheck lists, with and without the SDK prefix.
    [
      'invalid configuration: ws_max_connections: ws_max_connections must be at least 1 / ws_max_connections 不能小于 1',
      '配置参数无效：ws_max_connections 不能小于 1',
      'Invalid configuration: ws_max_connections must be at least 1'
    ],
    [
      'invalid configuration: originator: must not contain control characters / 不能包含控制字符; ws_max_connections: out of range / 超出范围',
      '配置参数无效：originator: 不能包含控制字符；ws_max_connections: 超出范围',
      'Invalid configuration: originator: must not contain control characters; ws_max_connections: out of range'
    ],
    [
      'originator: bad value / 取值无效; a/b: needs a / b / 需要 a / b 两项; note: raw only',
      'originator: 取值无效；a/b: 需要 a / b 两项；note: raw only',
      'originator: bad value; a/b: needs a / b; note: raw only'
    ],
    [
      'invalid configuration: : settings must be a JSON object / 设置必须是 JSON 对象',
      '配置参数无效：设置必须是 JSON 对象',
      'Invalid configuration: settings must be a JSON object'
    ]
  ])('localizes backend message %s', (raw, zh, en) => {
    useMessages()
    locale.value = 'zh'
    expect(localizeMessage(raw)).toBe(zh)
    locale.value = 'en'
    expect(localizeMessage(raw)).toBe(en)
  })
})
