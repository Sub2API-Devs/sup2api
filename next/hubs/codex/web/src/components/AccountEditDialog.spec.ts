import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElInputNumber, ElMessage } from 'element-plus'
import * as hub from '@/api/hub'
import type { GptAccount } from '@/api/types'
import { kit, testProxy } from '@/kit'
import { makeAccount } from '@/testing/accounts'
import AccountEditDialog from './AccountEditDialog.vue'
import TimezoneSelect from './TimezoneSelect.vue'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  testProxy: vi.fn()
}))
enableAutoUnmount(afterEach)

describe('AccountEditDialog', () => {
  const account = makeAccount({
    status: 'auth_expired',
    proxy_display: 'http://u***@h:1',
    originator: 'custom',
    user_agent: 'custom/1.0',
    auto_reset_mode: 'on',
    auto_reset_threshold_dir: 'gte',
    auto_reset_days: 3
  })
  let update: MockInstance<typeof hub.updateAccount>

  beforeEach(() => {
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    update = vi.spyOn(hub, 'updateAccount').mockResolvedValue(account)
  })

  async function open(fields: Partial<GptAccount> = {}) {
    const wrapper = mount(AccountEditDialog, {
      props: { visible: true, account: { ...account, ...fields } },
      global: { plugins: [ElementPlus, kit], stubs: { teleport: true, transition: true, ElSelect: true } }
    })
    await flushPromises()
    const save = async () => {
      await wrapper.get('.el-dialog__footer .el-button--primary').trigger('click')
      await flushPromises()
      return update.mock.calls.map(([, payload]) => payload)
    }
    return { wrapper, save }
  }

  it('offers no account status and sends nothing that was not changed', async () => {
    const { wrapper, save } = await open()
    expect(wrapper.text()).toContain('账号名称')
    expect(wrapper.text()).not.toContain('账号状态')
    expect(await save()).toEqual([])
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(wrapper.emitted('update:visible')).toEqual([[false]])
  })

  it('sends the changed name only', async () => {
    const { wrapper, save } = await open()
    await wrapper.get('.el-dialog__body input').setValue(' renamed ')
    expect(await save()).toEqual([{ name: 'renamed' }])
  })

  it('sends both parts of a changed client identity and null for a cleared override', async () => {
    const { wrapper, save } = await open()
    await wrapper.findAll('.cxh-custom-item input')[1].setValue('custom/2.0')
    wrapper.getComponent(ElInputNumber).vm.$emit('update:modelValue', undefined)
    expect(await save()).toEqual([{ originator: 'custom', user_agent: 'custom/2.0', auto_reset_days: null }])
  })

  it('tests the proxy the account would have after saving', async () => {
    vi.mocked(testProxy).mockResolvedValue({ ok: true, verdict: 'reachable', latency_ms: 5 })
    const { wrapper } = await open()
    const button = () => wrapper.get('[data-testid="proxy-test-button"]')
    const mode = (value: string) => wrapper.get(`input[type="radio"][value="${value}"]`).setValue(true)
    const run = async () => {
      await button().trigger('click')
      await flushPromises()
      return vi.mocked(testProxy).mock.lastCall?.[0]
    }
    expect(await run()).toEqual({ account_id: 7 })
    await mode('replace')
    expect(button().attributes('disabled')).toBeDefined()
    await wrapper.get('.cxh-proxy-edit-box input.el-input__inner').setValue('socks5://h:2')
    expect(await run()).toEqual({ proxy_url: 'socks5://h:2' })
    expect(wrapper.find('[data-testid="proxy-test-result"]').exists()).toBe(true)
    await mode('keep')
    expect(await run()).toEqual({ account_id: 7 })
    await mode('clear')
    expect(button().attributes('disabled')).toBeDefined()
  })

  it('removes the proxy on request', async () => {
    const { wrapper, save } = await open()
    await wrapper.get('input[type="radio"][value="clear"]').setValue(true)
    expect(await save()).toEqual([{ proxy_url: '' }])
  })

  it('sends telemetry_mode only when changed', async () => {
    const { wrapper, save } = await open()
    const offRadios = wrapper.findAll('input[type="radio"][value="off"]')
    await offRadios[0].setValue(true)
    expect(await save()).toEqual([{ telemetry_mode: 'off' }])
  })

  const timezoneMode = (value: string) => `.cxh-timezone-fields input[type="radio"][value="${value}"]`

  it.each([
    ['proxy', 'global'],
    ['Asia/Tokyo', 'proxy']
  ])('shows the timezone setting %s and sends a change to %s only', async (timezone, next) => {
    const { wrapper, save } = await open({ timezone, effective_timezone: 'Asia/Tokyo' })
    const mode = timezone === 'proxy' ? 'proxy' : 'fixed'
    expect(wrapper.get<HTMLInputElement>(timezoneMode(mode)).element.checked).toBe(true)
    expect(wrapper.get('.cxh-timezone-current').text()).toContain('Asia/Tokyo')
    await wrapper.get(timezoneMode(next)).setValue(true)
    expect(await save()).toEqual([{ timezone: next }])
  })

  it('shows an account from before the setting existed as fixed to UTC and leaves it so', async () => {
    const { wrapper, save } = await open({ timezone: 'Etc/UTC', proxy_timezone: '', effective_timezone: 'Etc/UTC' })
    expect(wrapper.get<HTMLInputElement>(timezoneMode('fixed')).element.checked).toBe(true)
    expect(wrapper.getComponent(TimezoneSelect).props('modelValue')).toBe('Etc/UTC')
    expect(wrapper.find('[data-testid="timezone-pending"]').exists()).toBe(false)
    expect(await save()).toEqual([])
  })

  it('saves a fixed timezone only once one is chosen', async () => {
    const warning = vi.spyOn(ElMessage, 'warning').mockReturnValue(undefined as never)
    const { wrapper, save } = await open({ timezone: 'global' })
    await wrapper.get(timezoneMode('fixed')).setValue(true)
    expect(await save()).toEqual([])
    expect(warning).toHaveBeenCalledWith('请选择一个时区，或改选其他方式')
    expect(wrapper.emitted('saved')).toBeUndefined()
    wrapper.getComponent(TimezoneSelect).vm.$emit('update:modelValue', 'Europe/Paris')
    expect(await save()).toEqual([{ timezone: 'Europe/Paris' }])
  })

  it.each([
    ['a proxy not looked up yet', { proxy_timezone: '' }, true],
    ['a proxy with a known timezone', { proxy_timezone: 'Asia/Tokyo' }, false],
    ['no proxy', { proxy_display: '', proxy_timezone: '' }, false]
  ])('tells whether the lookup is pending for %s', async (_name, fields, pending) => {
    const { wrapper } = await open(fields)
    expect(wrapper.text()).toContain('固定使用 UTC（Etc/UTC），不会改用全局时区')
    expect(wrapper.find('[data-testid="timezone-pending"]').exists()).toBe(pending)
  })
})
