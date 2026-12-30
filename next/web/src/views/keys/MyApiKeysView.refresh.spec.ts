import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest'
import { click, render, rowOf, tid } from './testing/apiKeysView'
import { key, mocks, server, summaryCalls } from './testing/apiKeysState'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { SAutoRefresh } from '@sub2api/ui'
import type { ApiKey } from '@/api/types'
import KeyEditor from './KeyEditor.vue'
import KeyUsageDrawer from './KeyUsageDrawer.vue'

const SECOND = 1000
const MINUTE = 60 * SECOND

describe('API key list refresh', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  /** The view after its first load, the requests of that load forgotten. */
  async function loaded() {
    const w = await render()
    expect(summaryCalls()).toHaveLength(2)
    mocks.list.mockClear()
    mocks.get.mockClear()
    return w
  }
  const pass = async (ms: number) => {
    await vi.advanceTimersByTimeAsync(ms)
    await flushPromises()
  }
  const limits = (w: VueWrapper) => rowOf(w, 'laptop').findAll('[data-limit]').map(p => p.text())

  it('reloads the list every 10 s without the usage summaries, the rows never dimmed', async () => {
    const w = await loaded()
    expect(w.getComponent(SAutoRefresh).props('modelValue')).toBe(10)
    server.stored = [key({ live: { rpm: 60, tpm: 900, concurrency: 2 } })]
    let answer = () => {}
    const list = mocks.list.getMockImplementation()!
    mocks.list.mockImplementationOnce(async (...args: unknown[]) => {
      await new Promise<void>(done => (answer = done))
      return list(...args)
    })
    await pass(10 * SECOND)
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(w.find('table[aria-busy], tbody tr.opacity-60').exists()).toBe(false)
    expect(limits(w)).toEqual(['1', '12/60', '300'])
    answer()
    await pass(0)
    expect(limits(w)).toEqual(['2', '60/60', '900'])
    await pass(30 * SECOND)
    expect(mocks.list).toHaveBeenCalledTimes(4)
    expect(summaryCalls()).toHaveLength(0)
  })

  it('refreshes the usage by itself only once it is 5 minutes old and a key was used since', async () => {
    server.stored = [key({ last_used_at: new Date().toISOString() })]
    await loaded()
    await pass(6 * MINUTE)
    expect(summaryCalls()).toHaveLength(0)
    server.stored = [key({ last_used_at: new Date().toISOString() })]
    await pass(10 * SECOND)
    expect(summaryCalls()).toHaveLength(2)
    server.stored = [key({ last_used_at: new Date().toISOString() })]
    await pass(4 * MINUTE)
    expect(summaryCalls()).toHaveLength(2)
  })

  it('takes the uses listed by a manual refresh as covered by its usage', async () => {
    const w = await loaded()
    server.stored = [key({ last_used_at: new Date().toISOString() })]
    await click(w, 'auto-refresh-now')
    expect(summaryCalls()).toHaveLength(2)
    await pass(6 * MINUTE)
    expect(summaryCalls()).toHaveLength(2)
    server.stored = [key({ last_used_at: new Date().toISOString() })]
    await pass(10 * SECOND)
    expect(summaryCalls()).toHaveLength(4)
  })

  it('loads the list and the usage from the refresh button and when the usage drawer closes', async () => {
    const w = await loaded()
    await click(w, 'auto-refresh-now')
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(summaryCalls()).toHaveLength(2)
    await click(rowOf(w, 'laptop'), 'open-key-usage')
    mocks.list.mockClear()
    mocks.get.mockClear()
    w.getComponent(KeyUsageDrawer).vm.$emit('close')
    await flushPromises()
    expect(w.find(tid('key-usage-drawer')).exists()).toBe(false)
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(summaryCalls()).toHaveLength(2)
  })

  it('never asks for usage without the permission', async () => {
    mocks.permissions.delete('usage:self:read')
    const w = await render()
    await click(w, 'auto-refresh-now')
    await pass(11 * MINUTE)
    expect(mocks.get).not.toHaveBeenCalled()
  })

  it('keeps a change when a list read before it answers after it', async () => {
    const w = await loaded()
    const states = () => rowOf(w, 'laptop').get(tid('toggle-key')).text()
    const enabled = states()
    const stale = { items: [key()], page: { page: 1, page_size: 20, total: 1 } }
    let answer = () => {}
    mocks.list.mockImplementationOnce(() => new Promise(done => (answer = () => done(stale))))
    await pass(10 * SECOND)
    expect(mocks.list).toHaveBeenCalledTimes(1)

    server.stored = [key({ status: 'disabled' })]
    mocks.patch.mockResolvedValueOnce(key({ status: 'disabled' }))
    await click(rowOf(w, 'laptop'), 'toggle-key')
    const disabled = states()
    expect(disabled).not.toBe(enabled)
    answer()
    await pass(0)
    expect(states()).toBe(disabled)
    // The list was asked for again, and only that answer counts.
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it('waits while the editor is open or a key is being changed, and stops when switched off', async () => {
    const w = await loaded()
    await click(rowOf(w, 'laptop'), 'edit-key')
    await pass(MINUTE)
    expect(mocks.list).not.toHaveBeenCalled()
    w.getComponent(KeyEditor).vm.$emit('update:open', false)
    await pass(10 * SECOND)
    expect(mocks.list).toHaveBeenCalledTimes(1)

    let answer = (_: ApiKey) => {}
    mocks.patch.mockImplementationOnce(() => new Promise<ApiKey>(done => (answer = done)))
    await click(rowOf(w, 'laptop'), 'toggle-key')
    await pass(MINUTE)
    expect(mocks.list).toHaveBeenCalledTimes(1)
    answer(key({ status: 'disabled' }))
    await pass(10 * SECOND)
    expect(mocks.list).toHaveBeenCalledTimes(2)

    w.getComponent(SAutoRefresh).vm.$emit('update:modelValue', 0)
    await pass(MINUTE)
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })
})
