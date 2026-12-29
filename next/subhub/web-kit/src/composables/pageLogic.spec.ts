import { defineComponent } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { HubApiError } from '../api/createClient'
import { kit } from '../testing/kit'
import { useDevicePolling, type DevicePollAnswer } from './useDevicePolling'
import { useHubSettings } from './useHubSettings'
import { normalizeModels, probeErrorCode, probeStatusCode, useProbeRun, type ProbeResult } from './useProbeRun'

enableAutoUnmount(afterEach)

/** Runs a composable inside a component of the console. */
function run<T>(setup: () => T) {
  let result!: T
  const wrapper = mount(defineComponent({ setup: () => ((result = setup()), () => null) }), { global: { plugins: [kit] } })
  return { result, wrapper }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => (resolve = done))
  return { promise, resolve }
}

describe('useHubSettings', () => {
  const load = vi.fn<() => Promise<{ size: number }>>()
  const save = vi.fn<(form: { size: number }) => Promise<{ size: number }>>()

  beforeEach(() => {
    kit.client.setAuthSession('t', { id: 1, username: 'root', role: 'admin' })
    load.mockReset().mockResolvedValue({ size: 4 })
    save.mockReset().mockImplementation(async (form) => form)
  })

  it('has nothing to edit or save until the current settings are known', async () => {
    load.mockRejectedValueOnce(new Error('down'))
    const { result } = run(() => useHubSettings({ load, save }))
    expect(result.locked.value).toBe(true)
    await flushPromises()
    expect([result.form.value, result.loadFailed.value, result.locked.value]).toEqual([null, true, true])
    expect(await result.submit()).toBe(false)
    expect(save).not.toHaveBeenCalled()
    await result.reload()
    expect([result.form.value, result.loadFailed.value, result.locked.value]).toEqual([{ size: 4 }, false, false])
  })

  it('locks the form while saving and then shows what the Hub kept', async () => {
    const { result } = run(() => useHubSettings({ load, save }))
    await flushPromises()
    result.form.value!.size = 9
    expect(result.loaded.value).toEqual({ size: 4 })
    const answer = deferred<{ size: number }>()
    save.mockReturnValueOnce(answer.promise)
    const saving = result.submit()
    expect(result.locked.value).toBe(true)
    expect(await result.submit()).toBe(false)
    answer.resolve({ size: 8 })
    expect(await saving).toBe(true)
    expect(save.mock.calls).toEqual([[{ size: 9 }]])
    expect([result.form.value, result.loaded.value, result.locked.value]).toEqual([{ size: 8 }, { size: 8 }, false])
  })

  it('keeps the edits when saving fails and locks everything for a viewer', async () => {
    const { result } = run(() => useHubSettings({ load, save }))
    await flushPromises()
    result.form.value!.size = 9
    save.mockRejectedValueOnce(new Error('down'))
    expect(await result.submit()).toBe(false)
    expect([result.form.value, result.locked.value]).toEqual([{ size: 9 }, false])
    kit.client.setAuthSession('t', { id: 2, username: 'eve', role: 'viewer' })
    expect(result.locked.value).toBe(true)
  })
})

describe('useDevicePolling', () => {
  const session = { session_id: 's1', verification_url: 'https://example.com/', user_code: 'ABCD', interval: 2, expires_in: 600 }
  const start = vi.fn<() => Promise<typeof session>>()
  const poll = vi.fn<(id: string) => Promise<DevicePollAnswer>>()
  const onDone = vi.fn()
  const open = () => run(() => useDevicePolling({ active: () => true, start, poll, onDone })).result

  beforeEach(() => {
    vi.useFakeTimers()
    start.mockReset().mockResolvedValue(session)
    poll.mockReset().mockResolvedValue({ status: 'pending' })
    onDone.mockReset()
  })
  afterEach(() => vi.useRealTimers())

  it('asks at the interval of the Hub until it is done, then leaves no timer', async () => {
    const flow = open()
    await flow.restart()
    expect([flow.phase.value, flow.remainingSec.value]).toEqual(['polling', 600])
    poll.mockResolvedValueOnce({ status: 'pending', interval: 10 })
    await vi.advanceTimersByTimeAsync(2_000)
    await vi.advanceTimersByTimeAsync(9_000)
    expect(poll.mock.calls).toEqual([['s1']])
    poll.mockResolvedValueOnce({ status: 'done' })
    await vi.advanceTimersByTimeAsync(1_000)
    expect(onDone).toHaveBeenCalledWith({ status: 'done' })
    expect([flow.phase.value, vi.getTimerCount()]).toEqual(['idle', 0])
  })

  it.each([
    ['refused', new HubApiError('access_denied', 'denied', 403), 1, 'failed'],
    ['gone', new HubApiError('session_expired', 'gone', 400), 1, 'expired'],
    ['too many requests', new HubApiError('slow_down', 'slow', 429), 4, 'failed'],
    ['an outage', new HubApiError('upstream', 'no route', 502), 4, 'failed']
  ])('ends on a session that is %s', async (_name, error, polls, phase) => {
    poll.mockRejectedValue(error)
    const flow = open()
    await flow.restart()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(poll).toHaveBeenCalledTimes(polls)
    expect([flow.phase.value, vi.getTimerCount()]).toEqual([phase, 0])
    if (phase === 'failed') expect(flow.failureText.value).toBe(error.message)
  })

  it('forgives up to three failures in a row', async () => {
    const flow = open()
    await flow.restart()
    for (let i = 0; i < 3; i += 1) poll.mockRejectedValueOnce(new HubApiError('upstream', 'no route', 502))
    await vi.advanceTimersByTimeAsync(8_000)
    expect([poll.mock.calls.length, flow.phase.value]).toEqual([4, 'polling'])
  })

  it('expires with the code, and falls back to a general message without one from the Hub', async () => {
    start.mockResolvedValue({ ...session, expires_in: 3 })
    const flow = open()
    await flow.restart()
    await vi.advanceTimersByTimeAsync(3_000)
    expect([flow.phase.value, vi.getTimerCount()]).toEqual(['expired', 0])
    poll.mockResolvedValue({ status: 'error' })
    await flow.restart()
    await vi.advanceTimersByTimeAsync(2_000)
    expect([flow.phase.value, flow.failureText.value]).toEqual(['failed', '设备码授权失败'])
  })

  it('leaves no timer when unmounted while the code is on its way', async () => {
    const answer = deferred<typeof session>()
    start.mockReturnValue(answer.promise)
    const { result, wrapper } = run(() => useDevicePolling({ active: () => true, start, poll, onDone }))
    void result.restart()
    wrapper.unmount()
    answer.resolve(session)
    await flushPromises()
    expect([vi.getTimerCount(), result.device.value]).toEqual([0, null])
  })
})

describe('useProbeRun', () => {
  const accounts = [{ id: 1 }, { id: 2 }, { id: 3 }]
  const onCompleted = vi.fn()
  const create = () => run(() => useProbeRun<{ id: number }, ProbeResult>({ concurrency: 2, onCompleted }))
  beforeEach(() => void onCompleted.mockReset())

  it('tests accounts side by side and the models of one in turn', async () => {
    const { result } = create()
    const answers: (() => void)[] = []
    const sent: string[] = []
    const done = result.start(accounts, ['a', 'b'], ({ id }, model) => {
      sent.push(`${id}${model}`)
      return new Promise((resolve) => answers.push(() => resolve({ ok: model === 'a' })))
    })
    expect(sent).toEqual(['1a', '2a'])
    for (let i = 0; i < 6; i += 1) {
      answers[i]()
      await flushPromises()
    }
    await done
    expect(sent).toEqual(['1a', '2a', '1b', '2b', '3a', '3b'])
    expect([result.count('success'), result.count('failed'), result.running.value]).toEqual([3, 3, false])
    expect(onCompleted).toHaveBeenCalledTimes(1)
  })

  it('skips what is queued when stopped and lets the rest finish', async () => {
    const { result } = create()
    const answer = deferred<ProbeResult>()
    const done = result.start(accounts, ['a'], () => answer.promise)
    result.stop()
    expect([result.stopping.value, result.count('running'), result.count('stopped')]).toEqual([true, 2, 1])
    answer.resolve({ ok: true })
    await done
    expect([result.stopping.value, result.count('success'), result.count('stopped')]).toEqual([false, 2, 1])
  })

  it('drops the answers of a run that was reset', async () => {
    const { result } = create()
    const answer = deferred<ProbeResult>()
    const done = result.start(accounts, ['a', 'b'], () => answer.promise)
    result.reset()
    answer.resolve({ ok: true })
    await done
    expect(result.probes.value).toEqual([])
    expect(onCompleted).not.toHaveBeenCalled()
  })

  it('tells status and code of refused and of unanswered requests', async () => {
    const { result } = create()
    await result.start([{ id: 1 }], ['a', 'b', 'c'], async (_account, model) => {
      if (model === 'a') throw new HubApiError('proxy_error', 'down', 502)
      if (model === 'b') throw new HubApiError('network_error', 'offline', 0)
      return { ok: false, status_code: 429, error_code: 'limit' }
    })
    expect(result.probes.value.map((probe) => [probeStatusCode(probe), probeErrorCode(probe)])).toEqual([
      [502, 'proxy_error'],
      [undefined, 'network_error'],
      [429, 'limit']
    ])
  })

  it('normalizes model names', () => {
    expect(normalizeModels([' a ', 'b', 'a', ''])).toEqual(['a', 'b'])
  })
})
