import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { kit } from '../testing/kit'
import AccountKeyResultBox from './AccountKeyResultBox.vue'

const render = (props: InstanceType<typeof AccountKeyResultBox>['$props']) =>
  mount(AccountKeyResultBox, { props, global: { plugins: [ElementPlus, kit] } }).text()

describe('AccountKeyResultBox', () => {
  it('names the prefix, the plugin and the Hub of its console', () => {
    const text = render({ accountApiKey: 'cxh_ak_secret', account: { email: 'a@example.com', plan_type: 'edu_plus' } })
    expect(text).toContain('账号授权并入库成功')
    expect(text).toContain('Edu Plus')
    expect(text).toContain('请复制上方 cxh_ak_... 密钥并粘贴至 sup2api Codex 账号凭证')
    expect(text).toContain('仅加密保存在 Codex Hub')
  })

  it('prefers the plan label of the Hub and hides the key box without a key', () => {
    const text = render({ accountApiKey: '', isReauth: true, account: { plan_type: 'prolite' }, planLabel: 'Pro 5x' })
    expect(text).toContain('账号重新授权成功')
    expect(text).toContain('Pro 5x')
    expect(text).not.toContain('cxh_ak_')
  })
})
