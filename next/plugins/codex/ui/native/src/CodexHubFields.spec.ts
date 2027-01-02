import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import CodexAuthForm from './CodexAuthForm.vue'
import { clearAutomation } from './automation'
import { accountIssues, setHost } from './host'
import messages from './messages'
import { clearSubscriptions } from './subscription'

type Model = Record<string, unknown>

const KEY = { account_api_key: '******', remote_account_id: 7 }
/** What a Hub without the two settings answers. */
const OLD_REMOTE = {
  remote_account_id: 7,
  user_agent: '',
  originator: '',
  pin_user_agent_version: false,
  auto_reset_mode: 'inherit',
  auto_reset_days: null,
  auto_credits_mode: 'inherit'
}
const REMOTE = {
  ...OLD_REMOTE,
  timezone: 'Etc/UTC',
  effective_timezone: 'Etc/UTC',
  telemetry_mode: 'inherit'
}

let wrapper: VueWrapper<any> | undefined

/** The account form as the editor shows it, over a Hub with `remote` (null: it cannot be reached) and `settings`. */
async function openForm(opts: { mode: 'create' | 'edit'; remote?: object | null; settings?: object; value?: Model; can?: boolean }) {
  const get = vi.fn(async (path: string) =>
    path === '/hub/settings' ? { configured: true, reachable: Boolean(opts.settings), settings: opts.settings } : {}
  )
  const post = vi.fn(async (path: string) => {
    if (path === '/account/remote') return opts.remote ? { reachable: true, account: opts.remote } : { reachable: false, warning: 'down' }
    if (path === '/auth/codex/start') return { session_id: 's', authorize_url: 'https://auth.openai.com/a' }
    if (path === '/auth/codex/exchange') return { credentials: { account_api_key: 'cxh_ak_new', remote_account_id: 9 } }
    return { accounts: {} }
  })
  setHost({
    // The real placeholder names a time zone: a search for it must not find the placeholder.
    t: (key: string, params?: object) => {
      if (key === 'timezone.placeholder') return messages.en.timezone.placeholder
      return params ? `${key}:${JSON.stringify(params)}` : key
    },
    i18n: { locale: ref('en'), formatDateTime: String, t: (k: string) => k, text: String },
    can: () => opts.can ?? true,
    pluginApi: { get, post }
  } as unknown as PluginHost)
  const update = (modelValue: Model) => void wrapper?.setProps({ modelValue })
  const w = mount(CodexAuthForm, {
    props: {
      mode: opts.mode,
      account: opts.mode === 'edit' ? { id: 3, type: 'codex_oauth', credentials: {} } : null,
      accountType: { plugin_key: 'codex', type: 'codex_oauth' } as never,
      modelValue: opts.value ?? (opts.mode === 'edit' ? { ...KEY } : {}),
      'onUpdate:modelValue': update
    },
    attachTo: document.body
  })
  wrapper = w
  await flushPromises()
  const el = (id: string) => w.find(`[data-testid="codex-${id}"]`)
  return {
    w,
    get,
    el,
    has: (id: string) => el(id).exists(),
    chosen: (id: string) => w.findAll<HTMLInputElement>(`[data-testid="codex-${id}"] input`).find((i) => i.element.checked)?.element.value,
    pick: async (id: string, value: string) => {
      await w.get(`[data-testid="codex-${id}"] input[value="${value}"]`).setValue(true)
      await flushPromises()
    },
    pickZone: async (name: string) => {
      const input = w.get('[data-testid="codex-timezone-select"] input')
      await input.trigger('focus')
      await input.setValue(name)
      await input.trigger('keydown', { key: 'Enter' })
      await flushPromises()
    },
    /** What the editor submits, or null when the form refuses. */
    submit: async () => {
      const ok = await (w.vm as unknown as { validate: () => Promise<boolean> }).validate()
      await flushPromises()
      return ok ? (w.props('modelValue') as Model) : null
    }
  }
}

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  clearAutomation()
  clearSubscriptions()
  accountIssues.clear()
  setHost(null)
})

describe('the time zone and online session of a saved account', () => {
  it('shows what the Hub has and submits neither while untouched', async () => {
    const f = await openForm({ mode: 'edit', remote: REMOTE })
    expect(f.chosen('timezone-mode')).toBe('fixed')
    expect((f.el('timezone-select').get('input').element as HTMLInputElement).value).toBe('Etc/UTC')
    expect(f.el('timezone-current').text()).toBe('timezone.current:{"zone":"Etc/UTC"}')
    expect(f.chosen('session-mode')).toBe('inherit')
    expect(f.has('hub-fields-unset')).toBe(false)
    expect(f.w.emitted('update:modelValue')).toBeUndefined()
    expect(await f.submit()).toEqual(KEY)
  })

  it.each(['on', 'off'])('submits only the session mode %s', async (mode) => {
    const f = await openForm({ mode: 'edit', remote: REMOTE })
    await f.pick('session-mode', mode)
    expect(await f.submit()).toEqual({ ...KEY, telemetry_mode: mode })
    await f.pick('session-mode', 'inherit')
    expect(await f.submit()).toEqual(KEY)
  })

  it('submits only the time zone, asks for one, and nothing after going back', async () => {
    const f = await openForm({ mode: 'edit', remote: { ...REMOTE, timezone: 'proxy' } })
    await f.pick('timezone-mode', 'global')
    expect(await f.submit()).toEqual({ ...KEY, timezone: 'global' })

    await f.pick('timezone-mode', 'fixed')
    expect(await f.submit()).toBeNull()
    expect(f.el('timezone').text()).toContain('timezone.required')
    await f.pickZone('Asia/Shanghai')
    expect(await f.submit()).toEqual({ ...KEY, timezone: 'Asia/Shanghai' })

    await f.pick('timezone-mode', 'proxy')
    expect(await f.submit()).toEqual(KEY)
  })

  it('goes back to the stored time zone with "choose"', async () => {
    const f = await openForm({ mode: 'edit', remote: { ...REMOTE, timezone: 'Asia/Tokyo' } })
    await f.pick('timezone-mode', 'proxy')
    await f.pick('timezone-mode', 'fixed')
    expect((f.el('timezone-select').get('input').element as HTMLInputElement).value).toBe('Asia/Tokyo')
    expect(await f.submit()).toEqual(KEY)
  })

  it('says when the time zone of the proxy is not known yet', async () => {
    const following = { ...REMOTE, timezone: 'proxy', has_proxy: true }
    expect((await openForm({ mode: 'edit', remote: following })).has('timezone-pending')).toBe(true)
    wrapper?.unmount()
    expect((await openForm({ mode: 'edit', remote: { ...following, proxy_timezone: 'Asia/Tokyo' } })).has('timezone-pending')).toBe(false)
    wrapper?.unmount()
    expect((await openForm({ mode: 'edit', remote: { ...following, has_proxy: false } })).has('timezone-pending')).toBe(false)
  })

  it('hides what an older Hub does not have, and still saves the rest', async () => {
    const f = await openForm({ mode: 'edit', remote: OLD_REMOTE })
    expect(f.has('hub-fields')).toBe(false)
    await f.pick('auto-credits-mode', 'on')
    expect(await f.submit()).toEqual({ ...KEY, auto_reset_mode: 'inherit', auto_credits_mode: 'on' })
    wrapper?.unmount()

    const before0005 = await openForm({ mode: 'edit', remote: { ...OLD_REMOTE, telemetry_mode: 'on' } })
    expect(before0005.has('timezone')).toBe(false)
    expect(before0005.chosen('session-mode')).toBe('on')
  })

  it('shows neither value of an account it could not read, like the other settings with a warning', async () => {
    const f = await openForm({ mode: 'edit', remote: null })
    expect(f.has('remote-warning')).toBe(true)
    expect(f.chosen('timezone-mode')).toBeUndefined()
    expect(f.chosen('session-mode')).toBeUndefined()
    expect(await f.submit()).toEqual(KEY)
    await f.pick('timezone-mode', 'global')
    expect(await f.submit()).toEqual({ ...KEY, timezone: 'global' })
  })

  it('shows a refusal of the server at the field', async () => {
    const f = await openForm({ mode: 'edit', remote: { ...REMOTE, timezone: 'proxy' } })
    await f.w.setProps({ errors: { timezone: 'bad zone', telemetry_mode: 'bad mode' } })
    expect(f.el('timezone').text()).toContain('bad zone')
    expect(f.el('session').text()).toContain('bad mode')
  })
})

describe('the time zone and online session of a new account', () => {
  const authorize = async (f: Awaited<ReturnType<typeof openForm>>) => {
    await f.w.get('[data-testid="codex-oauth-start"]').trigger('click')
    await flushPromises()
    await f.w.get('[data-testid="codex-oauth-callback"]').setValue('http://127.0.0.1:1455/auth/callback?code=c&state=s')
    await f.w.get('[data-testid="codex-oauth-complete"]').trigger('click')
    await flushPromises()
  }

  it('submits what was picked before the authorization', async () => {
    const f = await openForm({ mode: 'create', settings: { timezone: 'server' } })
    await f.pick('timezone-mode', 'fixed')
    await f.pickZone('Asia/Shanghai')
    await f.pick('session-mode', 'on')
    await authorize(f)
    expect(await f.submit()).toMatchObject({ account_api_key: 'cxh_ak_new', timezone: 'Asia/Shanghai', telemetry_mode: 'on' })

    // Authorizing once more keeps the picks.
    await f.w.get('[data-testid="codex-again"]').trigger('click')
    await authorize(f)
    expect(await f.submit()).toMatchObject({ timezone: 'Asia/Shanghai', telemetry_mode: 'on' })
  })

  it('leaves the defaults to the Hub when nothing was picked', async () => {
    const f = await openForm({ mode: 'create', settings: { timezone: 'server' } })
    expect(f.chosen('timezone-mode')).toBeUndefined()
    expect(f.has('hub-fields-unset')).toBe(true)
    await authorize(f)
    const sent = await f.submit()
    expect(sent).toMatchObject({ account_api_key: 'cxh_ak_new' })
    expect(sent).not.toHaveProperty('timezone')
    expect(sent).not.toHaveProperty('telemetry_mode')
  })

  it('hides both unless the Hub is known to have them', async () => {
    expect((await openForm({ mode: 'create', settings: { session_pool_size: 4 } })).has('hub-fields')).toBe(false)
    wrapper?.unmount()
    expect((await openForm({ mode: 'create' })).has('hub-fields')).toBe(false)
    wrapper?.unmount()
    const f = await openForm({ mode: 'create', settings: { timezone: 'server' }, can: false })
    expect(f.has('hub-fields')).toBe(false)
    expect(f.get).not.toHaveBeenCalled()
  })
})
