import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { apiRequest } from '@/api/client'
import SettingsView from './SettingsView.vue'

vi.mock('@/api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiRequest: vi.fn()
}))

const mockedRequest = vi.mocked(apiRequest)
const serverSettings = {
  originator: 'Codex Desktop',
  configured_originator: '',
  user_agent: 'Codex Desktop/0.180.0',
  configured_user_agent: '',
  telemetry_enabled: false,
  native_websocket: true,
  ws_max_connections: 32
}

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
})
