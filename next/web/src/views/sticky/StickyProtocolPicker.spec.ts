import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import { BUILTIN_PLATFORMS } from '@/composables/platforms'
import { learnProtocolLabels } from '@/views/accounts/protocols/protocolLabels'
import StickyProtocolPicker from './StickyProtocolPicker.vue'

// The protocols a sticky rule matches (design #25 §UB.7): named as in the
// account editor, with the protocols of plugin platforms among the options.
const api = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@sub2api/host', async original => ({ ...(await original<object>()), api }))
enableAutoUnmount(afterEach)

const bedrock = {
  id: 'bedrock',
  label: { en: 'Amazon Bedrock', zh: 'Amazon Bedrock' },
  builtin: false,
  endpoints: [{ id: 'converse', method: 'POST', path: '/model/:model/converse', protocol: 'bedrock.converse', billing: 'usage' }]
}

beforeEach(() => {
  vi.clearAllMocks()
  i18n.global.locale.value = 'zh'
  api.get.mockResolvedValue([...BUILTIN_PLATFORMS, bedrock])
})

async function render(modelValue: string[]) {
  const w = mount(StickyProtocolPicker, {
    props: { modelValue, 'onUpdate:modelValue': (v: string[]) => w.setProps({ modelValue: v }) },
    global: { plugins: [i18n] }
  })
  await flushPromises()
  return w
}
const chips = (w: Awaited<ReturnType<typeof render>>) => w.findAll('[data-testid="sticky-protocol"]')
/** Texts of the options still offered (SSelect numbers their values). */
const offered = (w: Awaited<ReturnType<typeof render>>) => w.findAll('optgroup option').map(o => o.text())

describe('sticky rule protocols', () => {
  it("offers a plugin platform's protocol under its platform and adds it to the rule", async () => {
    const w = await render(['anthropic.messages'])
    const group = w.findAll('optgroup').find(g => g.attributes('label') === 'Amazon Bedrock')!
    const option = group.get('option')
    expect(option.text()).toBe('bedrock.converse · POST /model/:model/converse')

    await w.get('select').setValue(option.attributes('value'))
    expect(w.props('modelValue')).toEqual(['anthropic.messages', 'bedrock.converse'])
    expect(chips(w).map(c => c.text())).toEqual(['Messages', 'bedrock.converse'])
    // once added it is no longer offered, and it is not "unknown"
    expect(offered(w)).not.toContain('bedrock.converse · POST /model/:model/converse')
    expect(w.text()).not.toContain('未知')
  })

  it('names protocols as the account editor does: the console name, or the label the server gave', async () => {
    learnProtocolLabels([{ protocol: 'bedrock.converse', label: { en: 'Bedrock Converse', zh: 'Bedrock Converse' } }])
    const w = await render(['openai.chat', 'bedrock.converse', 'anthropic.*', 'gone.protocol'])
    expect(chips(w).map(c => c.text())).toEqual(['Chat Completions', 'Bedrock Converse', 'anthropic.*', 'gone.protocol'])
    // a named protocol keeps its id in the tooltip; an id shown as it is stays monospace
    expect(w.find('[title="openai.chat · OpenAI · POST /v1/chat/completions"]').exists()).toBe(true)
    expect(chips(w).map(c => c.classes('font-mono'))).toEqual([false, false, true, true])
    expect(offered(w)).toContain('Responses · POST /v1/responses')
    expect(w.text()).toContain('未知')
    expect(w.text()).toContain('通配')
  })
})
