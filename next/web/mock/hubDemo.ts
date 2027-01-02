import { randomUUID } from 'node:crypto'
import { fail, on } from './router'

// Mock of a plugin whose accounts live on a separate service (a hub): two
// account types on one creation card, with a native credential form that logs
// the account in there, and Responses as the only declared protocol, so Chat
// and the other families are converted to it. Nothing leaves the mock: a
// login is done on the third poll.

const NAME = { en: 'Hub demo', zh: 'Hub 演示' }
const VERSION = '0.1.0'
const ASSET_BASE = `/plugin-ui/hub_demo/${VERSION}-dev`

const hubType = (type: string, method: { en: string; zh: string }) => ({
  plugin_key: 'hub_demo',
  plugin_name: NAME,
  plugin_version: VERSION,
  asset_base: ASSET_BASE,
  trust: 'official',
  type,
  label: { en: `Hub account · ${method.en}`, zh: `Hub 账号 · ${method.zh}` },
  description: { en: 'A subscription account kept by a separate hub service', zh: '保存在独立 Hub 服务上的订阅账号' },
  creation_group: 'hub_demo',
  auth_method_label: method,
  form: { mode: 'native', component: 'HubDemoForm' },
  sensitive_fields: ['account_key'],
  supports: ['openai'],
  subset: ['openai.responses'],
  suggested_protocols: ['anthropic.messages', 'gemini.generate', 'openai.chat'],
  suggested_model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images'] }]
})

export const hubDemoAccountTypes = [
  hubType('hub_oauth', { en: 'Browser login', zh: '浏览器登录' }),
  hubType('hub_device', { en: 'Device code', zh: '设备码' })
]

export const hubDemoUIPlugin = {
  key: 'hub_demo',
  version: VERSION,
  name: NAME,
  asset_base: ASSET_BASE,
  menus: [],
  pages: {},
  slots: [],
  native_entry: 'ui/native/entry.js',
  trust: 'official',
  host_ui_compat: '^4.0'
}

// A hand-written native entry (no build step): paste a key, or log in.
const ENTRY = `
import { defineComponent, h, ref } from 'vue'
import { nativeAccountFormProps, SCredentialForm, SField, SSecretInput, useCredentialForm } from '@sub2api/ui'
export function register(host) {
  host.registerComponent('HubDemoForm', defineComponent({
    props: nativeAccountFormProps,
    emits: ['update:modelValue'],
    setup(props, { emit, expose }) {
      const form = useCredentialForm(props, emit, { rules: { account_key: { required: true } } })
      expose({ validate: form.validate })
      const note = ref('')
      const login = async () => {
        note.value = 'Waiting for the login…'
        const { session_id } = await host.api.post('/p/hub_demo/login/start', {})
        for (;;) {
          await new Promise(ok => setTimeout(ok, 1000))
          const poll = await host.api.post('/p/hub_demo/login/poll', { session_id })
          if (poll.status === 'pending') continue
          form.set('account_key', poll.credentials.account_key)
          note.value = 'Logged in'
          return
        }
      }
      return () => h(SCredentialForm, { form }, () => [
        h(SField, { prop: 'account_key', label: 'Account key', hint: note.value }, () => h(SSecretInput, form.bind('account_key'))),
        h('button', { type: 'button', class: 'btn btn-secondary', onClick: login }, 'Log in')
      ])
    }
  }))
}
`

export function hubDemoAsset(path: string): { type: string; body: string } | null {
  return path === 'ui/native/entry.js' ? { type: 'text/javascript', body: ENTRY } : null
}

/** Mock counterpart of the plugin's ValidateCredentials. */
export function hubDemoCredentialErrors(creds: Record<string, unknown>) {
  if (typeof creds.account_key === 'string' && creds.account_key.trim()) return null
  return fail(400, 'invalid_argument', 'invalid credentials', {
    fields: [{ field: 'credentials.account_key', code: 'required', message: 'Log in or paste an account key first' }]
  })
}

const logins = new Map<string, number>()

on('POST', '/p/hub_demo/login/start', () => {
  const session_id = randomUUID()
  logins.set(session_id, 0)
  return { data: { session_id } }
})

on('POST', '/p/hub_demo/login/poll', (req) => {
  const id = String(req.body?.session_id || '')
  const polls = logins.get(id)
  if (polls === undefined) return fail(404, 'no_such_login', 'no such login / 登录不存在')
  logins.set(id, polls + 1)
  if (polls < 2) return { data: { status: 'pending' } }
  logins.delete(id)
  return { data: { status: 'done', credentials: { account_key: `hk-${id}` } } }
})
