import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElInputNumber, ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { setAuthSession } from '@/kit'
import { HttpFailure, mockHub, settingsDto } from '@/testing/fixtures'
import SettingsView from './SettingsView.vue'

enableAutoUnmount(afterEach)

async function mountView() {
  const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
  await flushPromises()
  const get = (id: string) => wrapper.get(`[data-testid="${id}"]`)
  const click = async (id: string) => {
    await get(id).trigger('click')
    await flushPromises()
  }
  return { wrapper, get, click }
}

const without = (key: string) => Object.fromEntries(Object.entries(settingsDto()).filter(([name]) => name !== key))

describe('SettingsView', () => {
  beforeEach(() => {
    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    for (const kind of ['success', 'warning', 'error'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
  })

  it.each([
    ['fails', () => { throw new HttpFailure(500, 'internal', 'down') }],
    ['answers nothing', () => ({})],
    ['leaves a setting out', () => without('require_proxy')],
    ['answers a wrong type', () => settingsDto({ session_idle_timeout_sec: '900' })]
  ])('offers no form and no saving when loading %s, and recovers on retry', async (_name, broken) => {
    let answer: () => unknown = broken
    const calls = mockHub({ 'GET /api/v1/settings': () => answer(), 'PUT /api/v1/settings': (call: { body: unknown }) => call.body })
    const { wrapper, get, click } = await mountView()
    expect(wrapper.find('form').exists()).toBe(false)
    expect(wrapper.text()).toContain('设置加载失败')
    expect(get('btn-save').attributes('disabled')).toBeDefined()
    await click('btn-save')
    expect(calls.filter((call) => call.method === 'PUT')).toEqual([])

    answer = () => settingsDto()
    await click('btn-retry')
    expect(wrapper.find('form').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('设置加载失败')
    expect(get('btn-save').attributes('disabled')).toBeUndefined()
  })

  it('shows every setting of the contract', async () => {
    mockHub({ 'GET /api/v1/settings': settingsDto() })
    const { wrapper } = await mountView()
    expect(wrapper.findAll('.agh-setting')).toHaveLength(Object.keys(settingsDto()).length)
    for (const title of ['上游传输与客户端会话', '出口与代理安全检查', '配额与家庭组保护', '请求规范化']) {
      expect(wrapper.text()).toContain(title)
    }
  })

  it('sends all settings back with the edits, unknown ones included, and shows what the Hub made of them', async () => {
    const calls = mockHub({
      'GET /api/v1/settings': settingsDto({ high_risk_proxy_hosts: null, added_later: { a: 1 } }),
      'PUT /api/v1/settings': (call: { body: Record<string, unknown> }) => ({ ...call.body, client_version: '9.9.9' })
    })
    const { wrapper, click } = await mountView()
    await wrapper.get('input[aria-label="客户端版本"]').setValue('2.0.0')
    await wrapper.get('input[aria-label="必须配置代理"]').trigger('change')
    await click('btn-save')
    expect(calls.at(-1)).toMatchObject({ method: 'PUT', path: '/api/v1/settings' })
    expect(calls.at(-1)?.body).toEqual(
      settingsDto({ high_risk_proxy_hosts: [], added_later: { a: 1 }, client_version: '2.0.0', require_proxy: true })
    )
    expect(ElMessage.success).toHaveBeenCalledWith('设置已保存')
    expect((wrapper.get('input[aria-label="客户端版本"]').element as HTMLInputElement).value).toBe('9.9.9')
  })

  it('turns the shared exit rule on and shows the agy path without offering to change it', async () => {
    const calls = mockHub({ 'GET /api/v1/settings': settingsDto(), 'PUT /api/v1/settings': (call: { body: unknown }) => call.body })
    const { wrapper, click } = await mountView()
    const agyBin = wrapper.get('input[aria-label="agy 程序路径"]')
    expect(agyBin.attributes('disabled')).toBeDefined()
    expect((agyBin.element as HTMLInputElement).value).toBe('/usr/local/bin/agy')
    await wrapper.get('input[aria-label="拦截共用出口"]').trigger('change')
    await click('btn-save')
    expect(calls.at(-1)?.body).toEqual(settingsDto({ block_shared_egress: true }))
  })

  it('keeps the edits when saving fails', async () => {
    mockHub({
      'GET /api/v1/settings': settingsDto(),
      'PUT /api/v1/settings': () => {
        throw new HttpFailure(400, 'invalid_request', 'bad / 无效')
      }
    })
    const { wrapper, click } = await mountView()
    const input = wrapper.get('input[aria-label="客户端版本"]')
    await input.setValue('2.0.0')
    await click('btn-save')
    expect((input.element as HTMLInputElement).value).toBe('2.0.0')
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('accepts 0 but not the gap below the lower limit', async () => {
    const calls = mockHub({ 'GET /api/v1/settings': settingsDto(), 'PUT /api/v1/settings': (call: { body: unknown }) => call.body })
    const { wrapper, click } = await mountView()
    const saves = () => calls.filter((call) => call.method === 'PUT').length
    const idle = wrapper.findAllComponents(ElInputNumber)[0]
    idle.vm.$emit('update:modelValue', 30)
    await click('btn-save')
    expect(saves()).toBe(0)
    expect(wrapper.text()).toContain('「会话空闲超时（秒）」只能是 0，或 60 到 86400')
    idle.vm.$emit('update:modelValue', 0)
    await click('btn-save')
    expect(saves()).toBe(1)
  })

  it('is read-only for a viewer', async () => {
    setAuthSession('s2h_live', { id: 2, username: 'eve', role: 'viewer' })
    mockHub({ 'GET /api/v1/settings': settingsDto() })
    const { wrapper, get } = await mountView()
    expect(get('btn-save').attributes('disabled')).toBeDefined()
    expect(wrapper.get('input[aria-label="客户端版本"]').attributes('disabled')).toBeDefined()
  })
})
