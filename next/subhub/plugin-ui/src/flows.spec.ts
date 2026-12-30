import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import HubDeviceFlow from './HubDeviceFlow.vue'
import HubKeyVerifyPanel from './HubKeyVerifyPanel.vue'
import HubOAuthFlow from './HubOAuthFlow.vue'
import { hubRules } from './hubRules'
import { createHubUi } from './hubUi'

const host = { t: (key: string) => key, i18n: { locale: ref('en') } } as unknown as PluginHost
const ui = createHubUi(() => host, 'acme')
const mounted: VueWrapper[] = []

function open(component: unknown, props: Record<string, unknown>) {
  const w = mount(component as typeof HubDeviceFlow, { props: { ui, ...props } as never })
  mounted.push(w)
  return {
    w,
    has: (id: string) => w.find(`[data-testid="acme-${id}"]`).exists(),
    text: (id: string) => w.get(`[data-testid="acme-${id}"]`).text(),
    type: (id: string, value: string) => w.get(`[data-testid="acme-${id}"]`).setValue(value),
    click: async (id: string) => {
      await w.get(`[data-testid="acme-${id}"]`).trigger('click')
      await flushPromises()
    }
  }
}
const deferred = <T>() => {
  let resolve!: (v: T) => void
  return { promise: new Promise<T>((r) => (resolve = r)), resolve }
}

beforeEach(() => {
  vi.useFakeTimers()
})
afterEach(() => {
  mounted.splice(0).forEach((w) => w.unmount())
  vi.useRealTimers()
})

describe('HubDeviceFlow', () => {
  const CODE = { session_id: 's', user_code: 'AB-CD', verification_url: 'https://x.test/device', interval: 1, expires_in: 600 }
  const begin = async (poll: () => Promise<unknown>, props: Record<string, unknown> = {}) => {
    const spy = vi.fn(poll)
    const f = open(HubDeviceFlow, { start: async () => CODE, poll: spy, ...props })
    await f.click('device-start')
    return { ...f, poll: spy }
  }
  const outage = () => Promise.reject(new ApiError(502, { code: 'hub_unreachable', message: 'away' }))

  it('survives three outages in a row, not four, and an answer starts the count anew', async () => {
    const answers = [outage, outage, outage, async () => ({ status: 'pending' }), outage, outage, outage, outage]
    const f = await begin(() => answers.shift()!())
    await vi.advanceTimersByTimeAsync(7100)
    expect(f.poll).toHaveBeenCalledTimes(7)
    expect(f.has('device-error')).toBe(false)
    await vi.advanceTimersByTimeAsync(9000)
    expect(f.poll).toHaveBeenCalledTimes(8)
    expect(f.text('device-error')).toContain('away')
  })

  it.each([400, 403, 404, 410])('ends at once on status %d', async (status) => {
    const f = await begin(() => Promise.reject(new ApiError(status, { code: 'session_expired', message: 'gone' })))
    await vi.advanceTimersByTimeAsync(9000)
    expect(f.poll).toHaveBeenCalledTimes(1)
    expect(f.text('device-error')).toContain('gone')
  })

  it.each([408, 429])('asks again after status %d', async (status) => {
    const f = await begin(() => Promise.reject(new ApiError(status, { code: 'busy', message: 'busy' })))
    await vi.advanceTimersByTimeAsync(2100)
    expect(f.poll).toHaveBeenCalledTimes(2)
  })

  it('has one poll on its way at a time, by the timer or by hand', async () => {
    const answer = deferred<unknown>()
    const f = await begin(() => answer.promise)
    await vi.advanceTimersByTimeAsync(1100)
    await f.click('device-poll')
    await vi.advanceTimersByTimeAsync(5000)
    expect(f.poll).toHaveBeenCalledTimes(1)
    answer.resolve({ status: 'done', result: { id: 1 } })
    await flushPromises()
    expect(f.w.emitted('authorized')).toEqual([[{ id: 1 }]])
  })

  it('drops the answer to a login given up, which must not end the polls of the next', async () => {
    const old = deferred<unknown>()
    const answers = [old.promise, new Promise(() => undefined)]
    const f = await begin(() => answers.shift() as Promise<unknown>)
    await vi.advanceTimersByTimeAsync(1100)
    await f.click('device-cancel')
    await f.click('device-start')
    await vi.advanceTimersByTimeAsync(1100)
    old.resolve({ status: 'done', result: { id: 1 } })
    await flushPromises()
    expect(f.w.emitted('authorized')).toBeUndefined()
    await f.click('device-poll')
    expect(f.poll).toHaveBeenCalledTimes(2)
  })

  it('keeps waiting while no ticket of the proxy can be had', async () => {
    let broken = false
    const f = await begin(async () => ({ status: 'pending' }), {
      proxyTicket: async () => {
        if (broken) throw new Error('no proxy')
        return 't'
      }
    })
    broken = true
    await vi.advanceTimersByTimeAsync(6100)
    expect(f.poll).not.toHaveBeenCalled()
    expect(f.text('device-notice')).toContain('no proxy')
    broken = false
    await vi.advanceTimersByTimeAsync(1100)
    expect(f.poll).toHaveBeenCalledWith('s', 't')
  })

  it('shows no code whose page is not https', async () => {
    const f = await begin(async () => ({}), { start: async () => ({ ...CODE, verification_url: 'javascript:alert(1)' }) })
    expect(f.has('device-code')).toBe(false)
    expect(f.text('device-error')).toContain('device.unsafeLink')
    await vi.advanceTimersByTimeAsync(5000)
    expect(f.poll).not.toHaveBeenCalled()
  })
})

describe('HubOAuthFlow', () => {
  const LINK = { session_id: 's', authorize_url: 'https://x.test/a' }

  it('exchanges the pasted answer with a fresh ticket', async () => {
    let n = 0
    const exchange = vi.fn(async () => ({ id: 1 }))
    const f = open(HubOAuthFlow, { start: async () => LINK, exchange, proxyTicket: async () => `t${++n}` })
    await f.click('oauth-start')
    await f.type('oauth-callback', ' http://localhost/cb?code=c ')
    await f.click('oauth-complete')
    expect(exchange).toHaveBeenCalledWith('s', 'http://localhost/cb?code=c', 't2')
    expect(f.w.emitted('authorized')).toEqual([[{ id: 1 }]])
    expect(f.w.emitted('busy')?.at(-1)).toEqual([false])
  })

  it('offers a new link once the Hub has forgotten the login', async () => {
    const f = open(HubOAuthFlow, {
      start: async () => LINK,
      exchange: () => Promise.reject(new ApiError(410, { code: 'session_expired', message: 'gone' }))
    })
    await f.click('oauth-start')
    await f.type('oauth-callback', 'code=c')
    await f.click('oauth-complete')
    expect(f.text('oauth-error')).toContain('gone')
    expect(f.text('oauth-retry')).toBe('oauth.regenerate')
  })

  it('does nothing while the form is not ready for a login', async () => {
    const start = vi.fn(async () => LINK)
    const f = open(HubOAuthFlow, { start, exchange: vi.fn(), beforeStart: () => false })
    await f.click('oauth-start')
    expect(start).not.toHaveBeenCalled()
  })
})

describe('HubKeyVerifyPanel', () => {
  it('drops the answer for the account shown before', async () => {
    const answer = deferred<unknown>()
    const rules = hubRules({ adminPrefix: 'ach_adm_', accountPrefix: 'ach_ak_' })
    const f = open(HubKeyVerifyPanel, { rules, verify: () => answer.promise, accountId: 1 })
    await f.type('key-input', 'ach_ak_1')
    await f.click('key-verify')
    await f.w.setProps({ accountId: 2 } as never)
    answer.resolve({ id: 1 })
    await flushPromises()
    expect(f.w.emitted('authorized')).toBeUndefined()
    expect(f.w.emitted('busy')).toEqual([[true], [false]])
  })
})
