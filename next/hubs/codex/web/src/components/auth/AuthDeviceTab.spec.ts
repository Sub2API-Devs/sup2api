import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { HubApiError, type DeviceSession } from '@subhub/web-kit'
import { localizeBilingualMessage, setLocale } from '@/kit'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, DevicePollResponse, GptAccount } from '@/api/types'
import AuthDeviceTab from './AuthDeviceTab.vue'

vi.mock('@/api/hub', () => ({
  startDeviceOAuth: vi.fn(),
  pollDeviceOAuth: vi.fn()
}))

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (reason?: unknown) => void
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const commonFields: AuthCommonFields = {
  name: 'device-pro-01',
  originator: 'Codex Desktop',
  user_agent: 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
}

const globalStubs = {
  'el-button': {
    props: ['loading', 'type', 'size', 'link', 'icon'],
    emits: ['click'],
    template: '<button type="button" @click="$emit(\'click\')"><slot /></button>'
  },
  'el-icon': {
    template: '<i><slot /></i>'
  }
}

describe('components/auth/AuthDeviceTab.vue', () => {
  const mockedStart = vi.mocked(startDeviceOAuth)
  const mockedPoll = vi.mocked(pollDeviceOAuth)

  beforeEach(() => {
    vi.useFakeTimers()
    mockedStart.mockReset()
    mockedPoll.mockReset()
    vi.spyOn(ElMessage, 'success').mockImplementation(
      () => ({ close: () => {} }) as ReturnType<typeof ElMessage.success>
    )
  })

  afterEach(() => {
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('completes device start -> poll pending -> poll done lifecycle and clears all timers', async () => {
    mockedStart.mockResolvedValueOnce({
      session_id: 'dev_sess_100',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'WXYZ-9876',
      interval: 4,
      expires_in: 600
    })

    const completedAccount = { id: 88, email: 'dev88@example.com', plan_type: 'plus' } as GptAccount
    mockedPoll
      .mockResolvedValueOnce({
        status: 'pending',
        interval: 3
      })
      .mockResolvedValueOnce({
        status: 'done',
        account: completedAccount,
        account_api_key: 'cxh_ak_device_issued_88'
      })

    const wrapper = mount(AuthDeviceTab, {
      props: { commonFields, active: true },
      global: { stubs: globalStubs }
    })

    await wrapper.find('button').trigger('click')
    await flushPromises()

    expect(mockedStart).toHaveBeenCalledWith(commonFields)
    expect(wrapper.text()).toContain('WXYZ-9876')
    expect(wrapper.text()).toContain('10:00')

    // First poll fires at 4s
    vi.advanceTimersByTime(4_000)
    await flushPromises()
    expect(mockedPoll).toHaveBeenCalledTimes(1)
    expect(mockedPoll).toHaveBeenCalledWith({
      ...commonFields,
      session_id: 'dev_sess_100'
    })

    // Second poll fires 3s later and completes
    vi.advanceTimersByTime(3_000)
    await flushPromises()
    expect(mockedPoll).toHaveBeenCalledTimes(2)

    const emitted = wrapper.emitted('completed')
    expect(emitted).toBeTruthy()
    expect(emitted?.[0]).toEqual([
      {
        account: completedAccount,
        account_api_key: 'cxh_ak_device_issued_88'
      }
    ])
    expect(vi.getTimerCount()).toBe(0)

    wrapper.unmount()
  })

  it('does NOT leak setInterval or poll timers when props.active becomes false while startDeviceOAuth is pending', async () => {
    const startDeferred = createDeferred<DeviceSession>()
    mockedStart.mockReturnValueOnce(startDeferred.promise)

    const wrapper = mount(AuthDeviceTab, {
      props: { commonFields, active: true },
      global: { stubs: globalStubs }
    })

    // Kick off startDeviceOAuth while active === true (pollStatus is still 'idle')
    await wrapper.find('button').trigger('click')
    expect(mockedStart).toHaveBeenCalledTimes(1)

    // Deactivate tab BEFORE startDeviceOAuth resolves
    await wrapper.setProps({ active: false })

    // Even if user switches back to the tab before the stale request finishes,
    // generation counter must reject the abandoned startDeviceOAuth response.
    await wrapper.setProps({ active: true })
    await wrapper.setProps({ active: false })

    startDeferred.resolve({
      session_id: 'stale_sess_1',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'LEAK-0001',
      interval: 2,
      expires_in: 600
    })
    await flushPromises()

    expect(vi.getTimerCount()).toBe(0)
    expect(wrapper.text()).not.toContain('LEAK-0001')

    vi.advanceTimersByTime(60_000)
    await flushPromises()
    expect(mockedPoll).not.toHaveBeenCalled()

    wrapper.unmount()
  })

  it('does NOT leak setInterval or poll timers when unmounted while startDeviceOAuth is pending', async () => {
    const startDeferred = createDeferred<DeviceSession>()
    mockedStart.mockReturnValueOnce(startDeferred.promise)

    const wrapper = mount(AuthDeviceTab, {
      props: { commonFields, active: true },
      global: { stubs: globalStubs }
    })

    await wrapper.find('button').trigger('click')
    expect(mockedStart).toHaveBeenCalledTimes(1)

    // Unmount component (e.g. dialog destroy-on-close) while startDeviceOAuth is still in flight
    wrapper.unmount()

    startDeferred.resolve({
      session_id: 'unmounted_sess_2',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'LEAK-0002',
      interval: 2,
      expires_in: 600
    })
    await flushPromises()

    expect(vi.getTimerCount()).toBe(0)
    vi.advanceTimersByTime(60_000)
    await flushPromises()
    expect(mockedPoll).not.toHaveBeenCalled()
  })

  it('does NOT schedule another poll when deactivated while pollDeviceOAuth is pending', async () => {
    mockedStart.mockResolvedValueOnce({
      session_id: 'dev_sess_poll_race',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'RACE-1234',
      interval: 3,
      expires_in: 600
    })

    const pollDeferred = createDeferred<DevicePollResponse>()
    mockedPoll.mockReturnValueOnce(pollDeferred.promise)

    const wrapper = mount(AuthDeviceTab, {
      props: { commonFields, active: true },
      global: { stubs: globalStubs }
    })

    await wrapper.find('button').trigger('click')
    await flushPromises()

    // Trigger in-flight poll
    vi.advanceTimersByTime(3_000)
    expect(mockedPoll).toHaveBeenCalledTimes(1)

    // Deactivate while pollDeviceOAuth is awaiting network response
    await wrapper.setProps({ active: false })
    expect(vi.getTimerCount()).toBe(0)

    pollDeferred.resolve({ status: 'pending', interval: 2 })
    await flushPromises()

    expect(vi.getTimerCount()).toBe(0)
    vi.advanceTimersByTime(30_000)
    await flushPromises()
    expect(mockedPoll).toHaveBeenCalledTimes(1)

    wrapper.unmount()
  })

  it('stops at once when the request is refused', async () => {
    mockedStart.mockResolvedValueOnce({
      session_id: 'gone',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'GONE-1234',
      interval: 2,
      expires_in: 600
    })
    mockedPoll.mockRejectedValue(new HubApiError('invalid_session', 'no such session', 404))
    const wrapper = mount(AuthDeviceTab, { props: { commonFields, active: true }, global: { stubs: globalStubs } })
    await wrapper.find('button').trigger('click')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(mockedPoll).toHaveBeenCalledTimes(1)
    expect(wrapper.get('.is-err').text()).toBe('no such session')
    expect(vi.getTimerCount()).toBe(0)
    wrapper.unmount()
  })

  it('does not open a verification page that is not https', async () => {
    mockedStart.mockResolvedValueOnce({
      session_id: 's',
      verification_url: 'javascript:alert(1)',
      user_code: 'EVIL-1234',
      interval: 2,
      expires_in: 600
    })
    const wrapper = mount(AuthDeviceTab, { props: { commonFields, active: true }, global: { stubs: globalStubs } })
    await wrapper.find('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="unsafe-link"]').exists()).toBe(true)
    expect(wrapper.html()).not.toContain('href="javascript')
    wrapper.unmount()
  })

  it.each([
    [
      'an error status',
      () =>
        Promise.resolve<DevicePollResponse>({
          status: 'error',
          message: 'device code login failed / 设备码登录失败: status 400'
        })
    ],
    [
      'repeated request failures',
      () =>
        Promise.reject(
          new HubApiError(
            'poll_failed',
            () => localizeBilingualMessage('device code login failed / 设备码登录失败: status 400'),
            502
          )
        )
    ]
  ])('re-localizes the visible message of %s on a language switch', async (_name, answer) => {
    mockedStart.mockResolvedValueOnce({
      session_id: 'dev_sess_err',
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: 'FAIL-1234',
      interval: 2,
      expires_in: 600
    })
    mockedPoll.mockImplementation(answer)
    const wrapper = mount(AuthDeviceTab, {
      props: { commonFields, active: true },
      global: { stubs: globalStubs }
    })
    await wrapper.find('button').trigger('click')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(wrapper.get('.is-err').text()).toBe('设备码登录失败: status 400')

    setLocale('en')
    await flushPromises()
    expect(wrapper.get('.is-err').text()).toBe('device code login failed: status 400')
    wrapper.unmount()
  })
})
