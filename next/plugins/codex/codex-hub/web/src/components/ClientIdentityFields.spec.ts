import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import ClientIdentityFields from './ClientIdentityFields.vue'

const mountFields = (props: { originator: string; userAgent: string }) =>
  mount(ClientIdentityFields, {
    props: {
      ...props,
      inheritFrom: 'default',
      fallbackOriginator: 'Codex Desktop',
      fallbackUserAgent: 'Codex Desktop/0.180.0 (default)'
    },
    global: { plugins: [ElementPlus] }
  })

describe('ClientIdentityFields', () => {
  it('shows the effective identity for display only while following the default', () => {
    const wrapper = mountFields({ originator: '', userAgent: '' })
    expect(wrapper.get('.el-radio-button.is-active').text()).toBe('跟随默认')
    expect(wrapper.get('.cxh-ua-code').text()).toBe('Codex Desktop/0.180.0 (default)')
    expect(wrapper.emitted()).not.toHaveProperty('update:originator')
    expect(wrapper.emitted()).not.toHaveProperty('update:userAgent')
  })

  it('offers the effective value as placeholder of a field left empty', () => {
    const wrapper = mountFields({ originator: '', userAgent: 'custom-agent/1.0' })
    const inputs = wrapper.findAll<HTMLInputElement>('.cxh-custom-inputs input')
    expect(inputs.map((input) => input.element.value)).toEqual(['', 'custom-agent/1.0'])
    expect(inputs[0].attributes('placeholder')).toBe('Codex Desktop')
  })
})
