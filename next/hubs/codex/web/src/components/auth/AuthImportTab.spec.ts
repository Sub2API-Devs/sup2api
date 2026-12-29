import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import * as hub from '@/api/hub'
import AuthImportTab from './AuthImportTab.vue'

enableAutoUnmount(afterEach)

describe('AuthImportTab', () => {
  beforeEach(() => {
    for (const kind of ['success', 'warning'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
  })

  it('replaces every token with a newly pasted account, so that two accounts never mix', async () => {
    const send = vi.spyOn(hub, 'importAccountTokens').mockResolvedValue({ account: null, account_api_key: '' })
    const tab = mount(AuthImportTab, { props: { commonFields: {} }, global: { plugins: [ElementPlus] } })
    const values = () => tab.findAll<HTMLInputElement>('.cxh-token-fields input').map((input) => input.element.value)
    const paste = (tokens: object) => tab.get('textarea').setValue(JSON.stringify({ tokens }))

    await paste({ access_token: 'at-1', refresh_token: 'rt-1', id_token: 'id-1' })
    expect(values()).toEqual(['at-1', 'rt-1', 'id-1'])
    await paste({ access_token: 'at-2' })
    expect(values()).toEqual(['at-2', '', ''])
    await tab.get('textarea').setValue('{"tokens":')
    expect(values()).toEqual(['at-2', '', ''])

    await tab.get('.cxh-submit-bar button').trigger('click')
    await flushPromises()
    expect(send.mock.calls).toEqual([[{ access_token: 'at-2', refresh_token: undefined, id_token: undefined }]])
  })

  it('imports nothing without an access token', async () => {
    const send = vi.spyOn(hub, 'importAccountTokens')
    const tab = mount(AuthImportTab, { props: { commonFields: {} }, global: { plugins: [ElementPlus] } })
    await tab.get('textarea').setValue('{"refresh_token":"rt"}')
    await tab.get('.cxh-submit-bar button').trigger('click')
    expect(send).not.toHaveBeenCalled()
    expect(ElMessage.warning).toHaveBeenCalledTimes(1)
  })
})
