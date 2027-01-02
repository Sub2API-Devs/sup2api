import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { apiRequest } from '@/kit'
import TimezoneSelect from '@/components/TimezoneSelect.vue'
import { OFFICIAL_CLIENT_PRESETS } from '@/utils/presets'
import SettingsView from './SettingsView.vue'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  apiRequest: vi.fn()
}))

const mockedRequest = vi.mocked(apiRequest)
const serverSettings = {
  originator: 'Codex Desktop',
  configured_originator: '',
  user_agent: 'Codex Desktop/0.180.0',
  configured_user_agent: 'Codex Desktop/0.180.0',
  timezone: 'server',
  server_timezone: 'Asia/Tokyo',
  telemetry_enabled: false,
  native_websocket: true,
  ws_max_connections: 32
}

enableAutoUnmount(afterEach)

describe('SettingsView', () => {
  beforeEach(() => {
    mockedRequest.mockReset()
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
  })

  it.each([
    ['fails', () => Promise.reject(new Error('down'))],
    ['returns something else', () => Promise.resolve({})]
  ])('blocks saving when loading %s and recovers after a reload', async (_name, answer) => {
    mockedRequest.mockImplementationOnce(answer)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    const headerButtons = () => wrapper.findAll('.cxh-header-btns button')
    const disabled = () => headerButtons().map((btn) => btn.attributes('disabled') !== undefined)

    expect(disabled()).toEqual([true, true])
    await flushPromises()
    expect(disabled()).toEqual([true, true])
    expect(wrapper.find('form').exists()).toBe(false)
    await headerButtons()[1].trigger('click')
    expect(mockedRequest).toHaveBeenCalledTimes(1)

    mockedRequest.mockResolvedValue(serverSettings)
    await wrapper.get('[data-testid="btn-reload-settings"]').trigger('click')
    await flushPromises()
    expect(disabled()).toEqual([false, false])
    expect(wrapper.find('[data-testid="btn-reload-settings"]').exists()).toBe(false)

    await headerButtons()[1].trigger('click')
    await flushPromises()
    expect(mockedRequest).toHaveBeenLastCalledWith('/api/v1/settings', {
      method: 'PUT',
      body: expect.objectContaining({ telemetry_enabled: false, ws_max_connections: 32, originator: '' })
    })
  })

  it('requires no proxy unless the operator turns it on', async () => {
    mockedRequest.mockResolvedValue(serverSettings)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const toggle = wrapper.get('input[role="switch"][aria-label="强制使用代理"]')
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(wrapper.text()).toContain('未配置代理的账号由客户端直接连接上游')
    await toggle.setValue(true)
    await wrapper.findAll('.cxh-header-btns button')[1].trigger('click')
    await flushPromises()
    expect(mockedRequest).toHaveBeenLastCalledWith('/api/v1/settings', {
      method: 'PUT',
      body: expect.objectContaining({ require_proxy: true })
    })
  })

  it('locks the form while saving', async () => {
    mockedRequest.mockResolvedValueOnce(serverSettings)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const inputs = () => wrapper.findAll('form input').map((input) => input.attributes('disabled') !== undefined)
    expect(inputs()).toContain(false)
    let answer!: (value: unknown) => void
    mockedRequest.mockReturnValueOnce(new Promise((resolve) => (answer = resolve)))
    await wrapper.findAll('.cxh-header-btns button')[1].trigger('click')
    expect(inputs()).not.toContain(false)
    answer(serverSettings)
    await flushPromises()
    expect(inputs()).toContain(false)
  })

  it('restores recommended defaults with optional activity reporting off by default', async () => {
    mockedRequest.mockResolvedValue({ ...serverSettings, telemetry_enabled: true })
    vi.spyOn(ElMessage, 'info').mockReturnValue(undefined as never)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()

    const keepaliveToggle = () => wrapper.get('input[role="switch"][aria-label="客户端在线会话保持"]')
    expect(keepaliveToggle().attributes('aria-checked')).toBe('true')
    expect(wrapper.text()).toContain('默认关闭')

    await wrapper.findAll('.cxh-header-btns button')[0].trigger('click')
    await flushPromises()
    expect(keepaliveToggle().attributes('aria-checked')).toBe('false')
  })

  it('refuses to save an empty User-Agent until the defaults are restored', async () => {
    mockedRequest.mockResolvedValue(serverSettings)
    vi.spyOn(ElMessage, 'info').mockReturnValue(undefined as never)
    const warning = vi.spyOn(ElMessage, 'warning').mockReturnValue(undefined as never)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const [restore, save] = wrapper.findAll('.cxh-header-btns button')

    await wrapper.findAll('.cxh-custom-inputs input')[1].setValue(' ')
    await save.trigger('click')
    expect(warning).toHaveBeenCalledWith('请填写 User-Agent，不能为空')
    expect(mockedRequest).toHaveBeenCalledTimes(1)

    await restore.trigger('click')
    expect(wrapper.get('.el-radio-button.is-active').text()).toBe(OFFICIAL_CLIENT_PRESETS[0].label)
    await save.trigger('click')
    await flushPromises()
    const { originator, userAgent } = OFFICIAL_CLIENT_PRESETS[0]
    expect(mockedRequest).toHaveBeenLastCalledWith('/api/v1/settings', {
      method: 'PUT',
      body: expect.objectContaining({ originator, user_agent: userAgent })
    })
  })

  it('shows the actual server timezone and saves another choice', async () => {
    mockedRequest.mockResolvedValue(serverSettings)
    const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    const select = wrapper.getComponent(TimezoneSelect)
    expect(select.text()).toContain('服务器时区（Asia/Tokyo）')

    select.vm.$emit('update:modelValue', 'Europe/Paris')
    await wrapper.findAll('.cxh-header-btns button')[1].trigger('click')
    await flushPromises()
    const { body } = mockedRequest.mock.lastCall![1] as { body: Record<string, unknown> }
    expect(body.timezone).toBe('Europe/Paris')
    expect(body).not.toHaveProperty('server_timezone')
  })
})
