import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { kit } from '../testing/kit'
import LoginView from './LoginView.vue'

vi.mock('vue-router', () => ({ useRouter: () => ({ replace: vi.fn() }) }))

describe('LoginView', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('switches rendered copy and visible validation errors together with the language', async () => {
    const wrapper = mount(LoginView, { global: { plugins: [ElementPlus, kit] }, attachTo: document.body })
    const errors = () => wrapper.findAll('.el-form-item__error').map((node) => node.text())

    await wrapper.get('[data-testid="btn-toggle-locale"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('Sign In to Console')
    expect(errors()).toEqual([])

    await wrapper.get('.cxh-login-btn').trigger('click')
    // Element Plus debounces the visible validation state.
    await vi.waitFor(() => expect(errors()).toEqual(['Please enter admin username', 'Please enter password']))

    await wrapper.get('[data-testid="btn-toggle-locale"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('登录管理控制台')
    await vi.waitFor(() => expect(errors()).toEqual(['请输入管理员账号', '请输入登录密码']))
    wrapper.unmount()
  })
})
