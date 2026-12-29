import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost, RequestOptions } from '@sub2api/host'
import { PROXY_TICKET_HEADER } from '@subhub/plugin-ui'
import AntigravityAuthForm from './AntigravityAuthForm.vue'
import { subscriptionCache } from './caches'
import { accountIssues, setHost } from './host'

type Answer = (path: string, body: any, opts?: RequestOptions) => unknown

let answer: Answer
let calls: Array<{ path: string; body: any; headers?: Record<string, string> }>
/** What POST /issue/summary answers; not listed in calls. */
let issues: Record<string, unknown>
let proxyTicket: ReturnType<typeof vi.fn<() => Promise<string>>>
let wrapper: VueWrapper | null = null
const locale = ref('en')

function createFakeHost(): PluginHost {
  const post = vi.fn(async (path: string, body?: unknown, opts?: RequestOptions) => {
    if (path === '/issue/summary') return { accounts: issues }
    calls.push({ path, body, ...(opts?.headers ? { headers: opts.headers } : {}) })
    const res = answer(path, body, opts)
    if (res instanceof Error) throw res
    return res
  })
  const unused = vi.fn(async () => {
    throw new Error('unexpected call')
  })
  return {
    t: (k: string) => k,
    i18n: {
      locale,
      formatDateTime: (v: unknown) => String(v ?? ''),
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? '')
    },
    can: () => true,
    pluginApi: { get: unused, post, put: unused, patch: unused, delete: unused }
  } as unknown as PluginHost
}

function mountForm(extraProps: Record<string, unknown> = {}) {
  wrapper = mount(AntigravityAuthForm, {
    props: {
      modelValue: {},
      mode: 'create',
      proxyTicket,
      accountType: { plugin_key: 'antigravity', type: 'antigravity_oauth' },
      ...extraProps
    },
    attachTo: document.body
  })
  return wrapper
}

const lastValue = (w: VueWrapper) =>
  (w.emitted('update:modelValue') as unknown[][] | undefined)?.at(-1)?.[0] as Record<string, unknown> | undefined

const selectTab = (w: VueWrapper, tab: 'oauth' | 'import' | 'key') =>
  w.get(`[data-testid="antigravity-auth-method"] input[value="${tab}"]`).setValue(true)

beforeEach(() => {
  locale.value = 'en'
  proxyTicket = vi.fn(async () => 'sealed-proxy-ticket-1')
  calls = []
  issues = {}
  answer = () => {
    throw new Error('unexpected route call')
  }
  setHost(createFakeHost())
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  subscriptionCache.clear()
  accountIssues.clear()
  setHost(null)
})

describe('AntigravityAuthForm', () => {
  it('runs Google OAuth start & exchange with outer proxyTicket and reuses pendingCreatedTarget on again()', async () => {
    answer = (path) => {
      if (path === '/auth/google/start') {
        return {
          session_id: 'sess-123',
          authorize_url: 'https://accounts.google.com/o/oauth2/v2/auth?state=abc',
          redirect_uri: 'http://localhost:51121/oauth-callback'
        }
      }
      if (path === '/auth/google/exchange') {
        return {
          credentials: {
            account_api_key: 'agh_ak_oauth_1',
            remote_account_id: 42,
            email: 'owner@example.com',
            plan_type: 'ultra',
            plan_label: 'Google AI Ultra',
            project_id: 'cloudaicompanion-prod-1'
          },
          account: {
            id: 42,
            email: 'owner@example.com',
            plan_type: 'ultra',
            plan_label: 'Google AI Ultra',
            project_id: 'cloudaicompanion-prod-1'
          }
        }
      }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm()
    // Validation fails before authorization
    expect(await (w.vm as any).validate()).toBe(false)
    expect(w.get('[data-testid="antigravity-validate-error"]').text()).toBe('validate.required')

    await w.get('[data-testid="antigravity-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[0]).toEqual({
      path: '/auth/google/start',
      body: {},
      headers: { [PROXY_TICKET_HEADER]: 'sealed-proxy-ticket-1' }
    })
    expect(w.get('[data-testid="antigravity-oauth-open"]').attributes('href')).toContain(
      'https://accounts.google.com/o/oauth2/v2/auth'
    )

    // Denied callback URL shows warning hint
    await w.get('[data-testid="antigravity-oauth-callback"]').setValue('http://localhost:51121/oauth-callback?error=access_denied')
    expect(w.get('[data-testid="antigravity-oauth-shape"]').text()).toBe('oauth.shape.denied')

    // Valid callback URL completes exchange
    await w.get('[data-testid="antigravity-oauth-callback"]').setValue('http://localhost:51121/oauth-callback?code=4/0AeanS01&state=abc')
    await w.get('[data-testid="antigravity-oauth-complete"]').trigger('click')
    await flushPromises()

    expect(calls[1]).toEqual({
      path: '/auth/google/exchange',
      body: {
        session_id: 'sess-123',
        callback_url: 'http://localhost:51121/oauth-callback?code=4/0AeanS01&state=abc'
      },
      headers: { [PROXY_TICKET_HEADER]: 'sealed-proxy-ticket-1' }
    })
    expect(lastValue(w)).toMatchObject({
      account_api_key: 'agh_ak_oauth_1',
      remote_account_id: 42,
      email: 'owner@example.com',
      plan_type: 'ultra',
      project_id: 'cloudaicompanion-prod-1'
    })
    expect(w.find('[data-testid="antigravity-authorized"]').exists()).toBe(true)

    // Clicking again() in create mode retains pendingCreatedTarget so re-auth updates account #42 in place
    await w.get('[data-testid="antigravity-again"]').trigger('click')
    await w.get('[data-testid="antigravity-oauth-start"]').trigger('click')
    await flushPromises()
    expect(calls[2].body).toEqual({
      remote_account_id: 42,
      account_api_key: 'agh_ak_oauth_1'
    })
  })

  it('imports a refresh token with proxyTicket and surfaces HTTPS verify_url while rejecting unsafe URLs', async () => {
    let returnedVerifyUrl = 'https://accounts.google.com/signin/continue?sarp=1'
    answer = (path) => {
      if (path === '/auth/token/import') {
        return {
          credentials: {
            account_api_key: 'agh_ak_imported_9',
            remote_account_id: 9,
            email: 'import@example.com',
            plan_type: 'pro'
          },
          account: {
            id: 9,
            email: 'import@example.com',
            plan_type: 'pro',
            status: 'verification_required',
            verify_url: returnedVerifyUrl
          }
        }
      }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm()
    await selectTab(w, 'import')
    await w.get('[data-testid="antigravity-import-input"]').setValue('1//0gRefreshTokenValue')
    await w.get('[data-testid="antigravity-import-email"]').setValue('import@example.com')
    await w.get('[data-testid="antigravity-import-submit"]').trigger('click')
    await flushPromises()

    expect(calls[0]).toEqual({
      path: '/auth/token/import',
      body: {
        raw_input: '1//0gRefreshTokenValue',
        email: 'import@example.com'
      },
      headers: { [PROXY_TICKET_HEADER]: 'sealed-proxy-ticket-1' }
    })
    expect(lastValue(w)?.account_api_key).toBe('agh_ak_imported_9')
    expect(w.get('[data-testid="antigravity-auth-verify-link"]').attributes('href')).toBe(
      'https://accounts.google.com/signin/continue?sarp=1'
    )

    // Unsafe javascript: verify_url must never render an external link
    await w.get('[data-testid="antigravity-again"]').trigger('click')
    await selectTab(w, 'import')
    returnedVerifyUrl = 'javascript:alert(1)'
    await w.get('[data-testid="antigravity-import-input"]').setValue('1//0gRefreshTokenValue2')
    await w.get('[data-testid="antigravity-import-submit"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="antigravity-auth-verify-notice"]').exists()).toBe(false)
  })

  it('verifies direct agh_ak_... account key and supports edit mode with /account/remote', async () => {
    answer = (path, body) => {
      if (path === '/account/remote') {
        expect(body).toEqual({ account_id: 77 })
        return {
          reachable: true,
          account: {
            id: 77,
            remote_account_id: 77,
            email: 'existing@example.com',
            plan_type: 'pro',
            project_id: 'proj-existing-77'
          }
        }
      }
      if (path === '/auth/key/verify') {
        return {
          credentials: {
            account_api_key: body.account_api_key,
            remote_account_id: 88,
            email: 'bound@example.com',
            plan_type: 'ultra',
            project_id: 'proj-bound-88'
          }
        }
      }
      throw new Error(`unexpected ${path}`)
    }

    const w = mountForm({
      mode: 'edit',
      account: { id: 77 },
      modelValue: { account_api_key: 'agh_ak_existing_77' }
    })
    await flushPromises()

    expect(w.get('[data-testid="antigravity-current"]').text()).toContain('existing@example.com')
    expect(w.get('[data-testid="antigravity-current"]').text()).toContain('proj-existing-77')
    expect(await (w.vm as any).validate()).toBe(true)

    // Open re-authorization and bind a new key
    await w.get('[data-testid="antigravity-reauth"]').trigger('click')
    await selectTab(w, 'key')

    // Reject key containing whitespace
    await w.get('[data-testid="antigravity-key-input"]').setValue('agh_ak_bad key')
    await w.get('[data-testid="antigravity-key-verify"]').trigger('click')
    expect(calls.filter((c) => c.path === '/auth/key/verify')).toHaveLength(0)

    await w.get('[data-testid="antigravity-key-input"]').setValue('agh_ak_new_88')
    await w.get('[data-testid="antigravity-key-verify"]').trigger('click')
    await flushPromises()

    expect(calls.at(-1)).toEqual({
      path: '/auth/key/verify',
      body: { account_api_key: 'agh_ak_new_88', account_id: 77 }
    })
    expect(lastValue(w)).toMatchObject({
      account_api_key: 'agh_ak_new_88',
      remote_account_id: 88,
      email: 'bound@example.com'
    })
  })

  it.each(['javascript:alert(1)', 'http://accounts.google.com/o/oauth2/v2/auth', 'https://u:p@accounts.google.com/', ''])(
    'refuses to open the authorization link %j',
    async (authorizeUrl) => {
      answer = () => ({ session_id: 's', authorize_url: authorizeUrl })
      const w = mountForm()
      await w.get('[data-testid="antigravity-oauth-start"]').trigger('click')
      await flushPromises()
      expect(w.find('[data-testid="antigravity-oauth-open"]').exists()).toBe(false)
      expect(w.find('[data-testid="antigravity-oauth-callback"]').exists()).toBe(false)
      expect(w.get('[data-testid="antigravity-oauth-error"]').text()).toContain('oauth.unsafeLink')
    }
  )

  it('keeps a link waiting for its callback while another method is looked at', async () => {
    answer = () => ({ session_id: 's', authorize_url: 'https://accounts.google.com/auth' })
    const w = mountForm()
    await w.get('[data-testid="antigravity-oauth-start"]').trigger('click')
    await flushPromises()
    await selectTab(w, 'key')
    expect(w.find('[data-testid="antigravity-oauth-flow"]').exists()).toBe(false)
    expect(await (w.vm as any).validate()).toBe(false)
    expect(w.get('[data-testid="antigravity-validate-error"]').text()).toBe('validate.inProgress')
    await selectTab(w, 'oauth')
    expect(w.find('[data-testid="antigravity-oauth-open"]').exists()).toBe(true)
  })

  it('leaves what the list shows alone before the account is saved', async () => {
    issues = { '7': { code: 'account_banned', message: '' } }
    let imported = { key: 'agh_ak_60', id: 60 }
    answer = (path) => {
      if (path === '/account/remote') return { reachable: true, account: { id: 50, remote_account_id: 50, email: 'saved@example.com' } }
      const account = { id: imported.id, remote_account_id: imported.id, email: 'imported@example.com', status: 'active' }
      return { credentials: { account_api_key: imported.key, remote_account_id: imported.id }, account }
    }
    const w = mountForm({ mode: 'edit', account: { id: 7 }, modelValue: { account_api_key: '******', remote_account_id: 50 } })
    await flushPromises()
    const run = async (method: 'import' | 'key') => {
      await selectTab(w, method)
      await w.get(`[data-testid="antigravity-${method}-input"]`).setValue('agh_ak_x')
      await w.get(`[data-testid="antigravity-${method === 'key' ? 'key-verify' : 'import-submit'}"]`).trigger('click')
      await flushPromises()
    }
    await w.get('[data-testid="antigravity-reauth"]').trigger('click')
    for (const method of ['key', 'import'] as const) {
      await run(method)
      expect(w.find('[data-testid="antigravity-authorized"]').exists()).toBe(true)
      expect(subscriptionCache.get(7)?.email).toBe('saved@example.com')
      await w.get('[data-testid="antigravity-again"]').trigger('click')
    }
    // Not even when the saved account itself was authorized again.
    imported = { key: 'agh_ak_50', id: 50 }
    await run('import')
    expect(subscriptionCache.get(7)?.email).toBe('saved@example.com')
    expect(accountIssues.of(7)?.code).toBe('account_banned')
  })
})
