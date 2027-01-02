import { computed, defineComponent, h, inject, provide, type ComputedRef } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { HubApiError } from '@subhub/web-kit'
import { testAccountLiveness } from '@/api/hub'
import type { GptAccount, TestAccountResult } from '@/api/types'
import {
  DEFAULT_TEST_MODEL,
  DEFAULT_TEST_PROMPT,
  OFFICIAL_CHAT_MODELS,
  OFFICIAL_CODEX_MODELS,
  formatTransportMeta
} from '@/utils/models'
import AccountModelTestDialog from './AccountModelTestDialog.vue'

vi.mock('@/api/hub', () => ({
  testAccountLiveness: vi.fn()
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

function makeAccount(overrides: Partial<GptAccount> & { id: number }): GptAccount {
  return {
    id: overrides.id,
    name: overrides.name ?? `acc-${overrides.id}`,
    auth_type: overrides.auth_type ?? 'oauth',
    email: overrides.email ?? `user${overrides.id}@example.com`,
    chatgpt_account_id: overrides.chatgpt_account_id ?? `acct_${overrides.id}`,
    plan_type: overrides.plan_type ?? 'pro',
    subscription_active_until: null,
    subscription_verified_at: null,
    installation_id: `inst_${overrides.id}`,
    originator: overrides.originator ?? 'Codex Desktop',
    user_agent:
      overrides.user_agent ??
      'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
    proxy_display: overrides.proxy_display ?? 'socks5://***@198.51.100.12:1080',
    token_expires_at: null,
    status: overrides.status ?? 'active',
    status_reason: '',
    telemetry_online: true,
    telemetry_sessions: 1,
    quota_5h_percent: 12,
    quota_5h_reset_at: null,
    quota_7d_percent: 30,
    quota_7d_reset_at: null,
    reset_credits_available: 2,
    reset_credits_updated_at: null,
    credits_has_credits: false,
    credits_unlimited: false,
    credits_balance: '',
    auto_reset_mode: 'inherit',
    auto_reset_threshold_dir: '',
    auto_reset_days: null,
    auto_credits_mode: 'inherit',
    telemetry_mode: overrides.telemetry_mode ?? 'inherit',
    account_api_key: '',
    account_api_key_prefix: 'cxh_ak_test',
    total_requests: 5,
    last_used_at: null,
    last_error: '',
    last_error_at: null,
    created_at: '',
    timezone: 'proxy',
    proxy_timezone: '',
    effective_timezone: 'Etc/UTC',
    updated_at: ''
  }
}

const TABLE_DATA_KEY = Symbol('tableData')
const RADIO_GROUP_KEY = Symbol('radioGroup')

const ElDialogStub = defineComponent({
  name: 'ElDialog',
  props: {
    modelValue: { type: Boolean, default: false },
    title: { type: String, default: '' }
  },
  emits: ['update:modelValue'],
  setup(props, { slots }) {
    return () =>
      props.modelValue
        ? h('div', { class: 'stub-dialog' }, [
            h('div', { class: 'stub-dialog-title' }, props.title),
            h('div', { class: 'stub-dialog-body' }, slots.default?.()),
            h('div', { class: 'stub-dialog-footer' }, slots.footer?.())
          ])
        : null
  }
})

const ElTableStub = defineComponent({
  name: 'ElTable',
  props: {
    data: { type: Array, default: () => [] }
  },
  setup(props, { slots }) {
    provide(
      TABLE_DATA_KEY,
      computed(() => props.data ?? [])
    )
    return () => h('div', { class: 'stub-table' }, slots.default?.())
  }
})

const ElTableColumnStub = defineComponent({
  name: 'ElTableColumn',
  props: {
    label: { type: String, default: '' }
  },
  setup(props, { slots }) {
    const rows = inject<ComputedRef<unknown[]>>(
      TABLE_DATA_KEY,
      computed(() => [])
    )
    return () =>
      h('div', { class: 'stub-col', 'data-col': props.label }, [
        ...rows.value.map((row, idx) =>
          h('div', { class: 'stub-cell', 'data-row': idx }, slots.default?.({ row, $index: idx }))
        )
      ])
  }
})

const ElRadioGroupStub = defineComponent({
  name: 'ElRadioGroup',
  props: ['modelValue', 'disabled', 'size'],
  emits: ['update:modelValue'],
  setup(props, { emit, slots, attrs }) {
    provide(RADIO_GROUP_KEY, {
      getValue: () => props.modelValue,
      select: (val: unknown) => {
        if (!props.disabled) emit('update:modelValue', val)
      }
    })
    return () => h('div', { ...attrs, class: 'stub-radio-group' }, slots.default?.())
  }
})

const ElRadioButtonStub = defineComponent({
  name: 'ElRadioButton',
  props: ['value'],
  setup(props, { slots }) {
    const group = inject<{ getValue: () => unknown; select: (v: unknown) => void } | null>(
      RADIO_GROUP_KEY,
      null
    )
    return () =>
      h(
        'button',
        {
          type: 'button',
          'data-radio-value': String(props.value),
          onClick: () => group?.select(props.value)
        },
        slots.default?.()
      )
  }
})

const ElSelectStub = defineComponent({
  name: 'ElSelect',
  props: ['modelValue', 'disabled', 'multiple'],
  emits: ['update:modelValue'],
  setup(props, { slots, attrs }) {
    return () =>
      h(
        'div',
        {
          ...attrs,
          class: 'stub-select',
          'data-selected': JSON.stringify(props.modelValue)
        },
        slots.default?.()
      )
  }
})

const ElInputStub = defineComponent({
  name: 'ElInput',
  props: ['modelValue', 'disabled', 'placeholder'],
  emits: ['update:modelValue'],
  setup(props, { emit, attrs }) {
    return () =>
      h('input', {
        ...attrs,
        value: props.modelValue,
        disabled: props.disabled,
        placeholder: props.placeholder,
        onInput: (e: Event) => emit('update:modelValue', (e.target as HTMLInputElement).value)
      })
  }
})

const globalStubs = {
  'el-dialog': ElDialogStub,
  'el-table': ElTableStub,
  'el-table-column': ElTableColumnStub,
  'el-radio-group': ElRadioGroupStub,
  'el-radio-button': ElRadioButtonStub,
  'el-select': ElSelectStub,
  'el-option': { template: '<span class="stub-option" />' },
  'el-input': ElInputStub,
  'el-form': { template: '<form @submit.prevent><slot /></form>' },
  'el-form-item': {
    props: ['label'],
    template: '<div class="stub-form-item"><label>{{ label }}</label><slot /></div>'
  },
  'el-tag': {
    props: ['type', 'size', 'effect'],
    template: '<span class="stub-tag" :data-tag-type="type"><slot /></span>'
  },
  'el-button': {
    props: ['loading', 'disabled', 'type', 'size', 'plain', 'link'],
    emits: ['click'],
    template:
      '<button type="button" :disabled="disabled" @click="!disabled && $emit(\'click\')"><slot /></button>'
  }
}

describe('components/AccountModelTestDialog.vue', () => {
  const mockedTest = vi.mocked(testAccountLiveness)

  beforeEach(() => {
    mockedTest.mockReset()
    vi.spyOn(ElMessage, 'warning').mockImplementation(
      () => ({ close: () => {} }) as ReturnType<typeof ElMessage.warning>
    )
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('exposes the full 10-model official Codex catalog and transport tag formatting', () => {
    expect(DEFAULT_TEST_MODEL).toBe('gpt-6.3-astra')
    expect(DEFAULT_TEST_PROMPT).toBe('Reply with OK only.')
    expect(OFFICIAL_CHAT_MODELS).toHaveLength(9)
    expect(OFFICIAL_CODEX_MODELS).toHaveLength(10)
    expect(OFFICIAL_CODEX_MODELS).toContain('gpt-6.3-astra')
    expect(OFFICIAL_CODEX_MODELS).toContain('gpt-image-2')
    expect(OFFICIAL_CODEX_MODELS).not.toContain('gpt-5.6-sol')
    expect(OFFICIAL_CODEX_MODELS).not.toContain('gpt-5.6-terra')
    expect(OFFICIAL_CODEX_MODELS).not.toContain('gpt-5.5')
    expect(OFFICIAL_CODEX_MODELS).not.toContain('gpt-5.4')

    expect(formatTransportMeta('ws')).toEqual({ label: 'WS 101', type: 'primary' })
    expect(formatTransportMeta('http')).toEqual({ label: 'HTTP SSE', type: 'info' })
    expect(formatTransportMeta('images_http')).toEqual({ label: 'Images HTTP', type: 'warning' })
  })

  it('executes multiple models on a single account strictly serially and renders transport, downgrade, tokens, output, and failures', async () => {
    const firstTurn = createDeferred<TestAccountResult>()
    const secondTurn = createDeferred<TestAccountResult>()

    mockedTest
      .mockImplementationOnce(() => firstTurn.promise)
      .mockImplementationOnce(() => secondTurn.promise)

    const account = makeAccount({
      id: 42,
      email: 'astra42@example.com',
      plan_type: 'pro',
      proxy_display: 'socks5://***@203.0.113.9:1080'
    })

    const wrapper = mount(AccountModelTestDialog, {
      props: {
        visible: true,
        account
      },
      global: { stubs: globalStubs }
    })

    // Single-account header shows #id, email, plan, proxy, and client identity
    const bannerText = wrapper.get('[data-testid="single-account-banner"]').text()
    expect(bannerText).toContain('#42')
    expect(bannerText).toContain('astra42@example.com')
    expect(bannerText).toContain('socks5://***@203.0.113.9:1080')
    expect(bannerText).toContain('MacOS · Desktop')

    // Select flagship preset (4 models) then narrow via select update to 2 models to verify strict serial order
    await wrapper.getComponent(ElSelectStub).vm.$emit('update:modelValue', [
      'gpt-6.3-astra',
      'gpt-5.6-luna'
    ])
    await flushPromises()

    await wrapper.get('[data-testid="btn-start-test"]').trigger('click')
    await flushPromises()

    // CRITICAL: Only the 1st model should have been dispatched while firstTurn is in-flight!
    expect(mockedTest).toHaveBeenCalledTimes(1)
    expect(mockedTest).toHaveBeenNthCalledWith(
      1,
      42,
      {
        model: 'gpt-6.3-astra',
        transport: 'auto',
        prompt: 'Reply with OK only.'
      },
      true
    )

    expect(wrapper.get('[data-testid="probe-summary"]').text()).toContain(
      '总计 2 项 · 进行中 1 · 可用 0 · 不可用 0'
    )
    expect(wrapper.text()).toContain('检测中...')
    expect(wrapper.text()).toContain('待检测')

    // Resolve 1st model (with model downgrade response_model -> gpt-6.2-sol over WS 101)
    firstTurn.resolve({
      ok: true,
      status: 'active',
      status_code: 200,
      transport: 'ws',
      model: 'gpt-6.3-astra',
      response_model: 'gpt-6.2-sol',
      latency_ms: 840,
      output_text: 'OK',
      input_tokens: 128,
      output_tokens: 6,
      reasoning_tokens: 0
    })
    await flushPromises()

    // Now and ONLY now does the 2nd model dispatch on the same account!
    expect(mockedTest).toHaveBeenCalledTimes(2)
    expect(mockedTest).toHaveBeenNthCalledWith(
      2,
      42,
      {
        model: 'gpt-5.6-luna',
        transport: 'auto',
        prompt: 'Reply with OK only.'
      },
      true
    )
    expect(wrapper.get('[data-testid="probe-summary"]').text()).toContain(
      '总计 2 项 · 进行中 1 · 可用 1 · 不可用 0'
    )

    // Complete 2nd model with an upstream failure (HTTP 429)
    secondTurn.resolve({
      ok: false,
      status: 'rate_limited',
      status_code: 429,
      transport: 'http',
      model: 'gpt-5.6-luna',
      response_model: 'gpt-5.6-luna',
      latency_ms: 310,
      error_code: 'usage_limit_reached',
      message: '5h 配额窗口已耗尽'
    })
    await flushPromises()

    const fullText = wrapper.text()
    expect(wrapper.get('[data-testid="probe-summary"]').text()).toContain(
      '总计 2 项 · 进行中 0 · 可用 1 · 不可用 1'
    )
    // Downgrade tag highlighted
    expect(fullText).toContain('-> gpt-6.2-sol')
    // Transports rendered
    expect(fullText).toContain('WS 101')
    expect(fullText).toContain('HTTP SSE')
    // Metrics & tokens rendered
    expect(fullText).toContain('840 ms')
    expect(fullText).toContain('In 128 / Out 6 / R 0')
    // Output & failure details rendered
    expect(fullText).toContain('✓ 可用')
    expect(fullText).toContain('OK')
    expect(fullText).toContain('✗ 不可用 (HTTP 429)')
    expect(fullText).toContain('[usage_limit_reached]')
    expect(fullText).toContain('5h 配额窗口已耗尽')

    // Emitted completed so parent view refreshes dashboard silently
    expect(wrapper.emitted('completed')).toHaveLength(1)
  })

  it('applies 1-click model presets and forwards custom transport (ws/http) and prompt payload', async () => {
    mockedTest.mockResolvedValue({
      ok: true,
      status_code: 200,
      transport: 'images_http',
      model: 'gpt-image-2',
      response_model: 'gpt-image-2',
      latency_ms: 1920,
      output_text: 'generated 1024x1024 image'
    })

    const account = makeAccount({ id: 7 })
    const wrapper = mount(AccountModelTestDialog, {
      props: {
        visible: true,
        account
      },
      global: { stubs: globalStubs }
    })

    // Click flagship preset -> selects 4 models
    await wrapper.get('[data-testid="preset-flagship"]').trigger('click')
    expect(wrapper.get('[data-testid="model-select"]').attributes('data-selected')).toBe(
      JSON.stringify(['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6.2-sol', 'gpt-5.6-luna'])
    )

    // Click all chat models preset -> selects 9 models
    await wrapper.get('[data-testid="preset-all_chat"]').trigger('click')
    expect(
      JSON.parse(wrapper.get('[data-testid="model-select"]').attributes('data-selected')!)
    ).toHaveLength(9)

    // Click image preset -> selects ['gpt-image-2']
    await wrapper.get('[data-testid="preset-image"]').trigger('click')
    expect(wrapper.get('[data-testid="model-select"]').attributes('data-selected')).toBe(
      JSON.stringify(['gpt-image-2'])
    )

    // Switch transport to 'http' and set custom prompt
    await wrapper.get('[data-radio-value="http"]').trigger('click')
    await wrapper.get('[data-testid="prompt-input"]').setValue('A minimal blue geometric cube')

    await wrapper.get('[data-testid="btn-start-test"]').trigger('click')
    await flushPromises()

    expect(mockedTest).toHaveBeenCalledTimes(1)
    expect(mockedTest).toHaveBeenCalledWith(
      7,
      {
        model: 'gpt-image-2',
        transport: 'http',
        prompt: 'A minimal blue geometric cube'
      },
      true
    )
    expect(wrapper.text()).toContain('Images HTTP')
    expect(wrapper.text()).toContain('generated 1024x1024 image')
  })

  it('bounds cross-account concurrency to 3 in batch mode, pre-selects active accounts, and supports stopping queued tasks', async () => {
    const accounts = [
      makeAccount({ id: 1, status: 'active' }),
      makeAccount({ id: 2, status: 'active' }),
      makeAccount({ id: 3, status: 'active' }),
      makeAccount({ id: 4, status: 'active' }),
      makeAccount({ id: 5, status: 'rate_limited' })
    ]

    const pendingByAccount = new Map<number, Deferred<TestAccountResult>>()
    mockedTest.mockImplementation((id: number) => {
      const d = createDeferred<TestAccountResult>()
      pendingByAccount.set(id, d)
      return d.promise
    })

    const wrapper = mount(AccountModelTestDialog, {
      props: {
        visible: true,
        account: null,
        accounts
      },
      global: { stubs: globalStubs }
    })

    // Active accounts (1, 2, 3, 4) are pre-selected; rate_limited account #5 is excluded by default
    expect(wrapper.get('[data-testid="batch-account-select"]').attributes('data-selected')).toBe(
      JSON.stringify([1, 2, 3, 4])
    )

    // Select all current page accounts -> includes #5
    await wrapper.get('[data-testid="btn-select-all-accounts"]').trigger('click')
    expect(wrapper.get('[data-testid="batch-account-select"]').attributes('data-selected')).toBe(
      JSON.stringify([1, 2, 3, 4, 5])
    )

    await wrapper.get('[data-testid="btn-start-test"]').trigger('click')
    await flushPromises()

    // Bounded concurrency of 3 workers: only accounts 1, 2, 3 are in flight initially!
    expect(mockedTest).toHaveBeenCalledTimes(3)
    expect([...pendingByAccount.keys()]).toEqual([1, 2, 3])

    // Stop remaining queued accounts (#4 and #5)
    await wrapper.get('[data-testid="btn-stop-test"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="probe-summary"]').text()).toContain('已停止 2')

    // Finish the 3 in-flight tasks (1 rejects with HubApiError, 2 & 3 succeed)
    pendingByAccount.get(1)!.reject(new HubApiError('auth_expired', 'Refresh token 已失效', 401))
    pendingByAccount.get(2)!.resolve({ ok: true, transport: 'ws', latency_ms: 420, output_text: 'OK' })
    pendingByAccount.get(3)!.resolve({ ok: true, transport: 'ws', latency_ms: 510, output_text: 'OK' })
    await flushPromises()

    // Queued accounts #4 and #5 were never called after stop!
    expect(mockedTest).toHaveBeenCalledTimes(3)
    expect(wrapper.get('[data-testid="probe-summary"]').text()).toContain(
      '总计 5 项 · 进行中 0 · 可用 2 · 不可用 1 · 已停止 2'
    )
    expect(wrapper.text()).toContain('✗ 不可用 (HTTP 401)')
    expect(wrapper.text()).toContain('[auth_expired]')
  })
})
