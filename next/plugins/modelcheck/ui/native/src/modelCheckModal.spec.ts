import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import '@sub2api/ui'
import { codexAccount, fixtureHost, result, stubs } from './test.fixture'
import type { ProbeItem } from './host'

enableAutoUnmount(afterEach)
afterEach(async () => {
  vi.useRealTimers()
  ;(await import('./host')).setHost(null)
})

const traceSample = {
  analysis: 'scored',
  valid_samples: 3,
  samples: [
    {
      expected_count: 200,
      attempts: [
        {
          outcome: 'ok' as const,
          elapsed_ms: 1420,
          finish_reason: 'stop',
          input_tokens: 96,
          output_tokens: 580,
          text: '14, 88, 203',
          text_bytes: 11,
          diagnostic: { parsed_numbers: 200, minimum_numbers: 110, accepted: true, raw_out_of_range_count: 0 }
        }
      ]
    }
  ]
}

describe('ModelCheckModal', () => {
  it('loads inspectable models, adds custom models, runs probes with polling, expands challenge trace and emits changed on rule models', async () => {
    vi.useFakeTimers()
    let seq = 0
    const store = new Map<number, ProbeItem>()

    const routes = {
      'GET /catalog': () => ({
        groups: [{ id: 1, name: 'codex-pool' }],
        accounts: [codexAccount(109, 'codex-team-02', ['gpt-6.3-astra', 'gpt-6.2-astra'])]
      }),
      'GET /results': () => ({
        stats: { total: 1, matched: 0, mismatched: 1, low_confidence: 0, insufficient: 0, pending: 0, running: 0, error: 0 },
        items: [result({ model: 'gpt-6.3-astra' })],
        page: { page: 1, page_size: 200, total: 1 }
      }),
      'POST /probe': vi.fn((b: { account_id: number; model: string }) => {
        const id = ++seq
        const item: ProbeItem = {
          id,
          account_id: b.account_id,
          model: b.model,
          verifier: 'ikale',
          protocol: 'openai.responses',
          state: 'running',
          latency_ms: 0,
          top_model: '',
          top_probability: 0,
          probability_status: '',
          top_candidates: [],
          valid_samples: 0,
          reference_built_at: '',
          message: ''
        }
        store.set(id, item)
        return { ...item }
      }),
      'GET /probes': vi.fn((q: { account_id: string; ids: string }) => {
        const ids = q.ids.split(',').map(Number)
        return {
          items: ids.map((id) => {
            const cur = store.get(id)!
            const mismatch = cur.model === 'gpt-6.3-astra'
            return {
              ...cur,
              state: mismatch ? 'mismatched' : 'matched',
              latency_ms: 1650,
              top_model: mismatch ? 'gpt-5.6-luna' : cur.model,
              top_probability: mismatch ? 0.991 : 0.964,
              probability_status: 'reference_calibrated',
              top_candidates: [
                { model: mismatch ? 'gpt-5.6-luna' : cur.model, probability: mismatch ? 0.991 : 0.964, score: 10 },
                { model: 'gpt-5.5', probability: 0.009, score: 1 }
              ],
              valid_samples: 3,
              reference_built_at: '2026-12-14T11:57:33.071Z',
              trace: traceSample
            }
          })
        }
      }),
      'POST /probe/cancel': vi.fn(() => ({ canceled: 0 }))
    }

    const { host, toast } = fixtureHost(routes)
    const { setHost } = await import('./host')
    setHost(host)
    const ModelCheckModal = (await import('./ModelCheckModal.vue')).default

    const w = mount(ModelCheckModal, {
      props: { open: true, account: { id: 109, name: 'codex-team-02' } },
      global: { stubs: { ...stubs, teleport: true } }
    })
    await flushPromises()

    expect(w.text()).toContain('gpt-6.3-astra')
    expect(w.text()).toContain('Covered')
    expect(w.text()).toContain('gpt-6.2-astra')

    // Reject whitespace in custom model, then add a valid custom model.
    await w.get('[data-testid="mc-modal-custom"]').setValue('bad model')
    await w.get('form.mc-modal-custom').trigger('submit')
    expect(w.text()).toContain('Invalid model ID')

    await w.get('[data-testid="mc-modal-custom"]').setValue('gpt-6-luna')
    await w.get('form.mc-modal-custom').trigger('submit')
    expect(w.text()).toContain('gpt-6-luna')
    expect(w.text()).toContain('Custom')
    expect(w.text()).toContain('Selected 1')

    // Run all 3 models concurrently and advance the poll timer.
    await w.get('[data-testid="mc-modal-run-all"]').trigger('click')
    await flushPromises()
    expect(routes['POST /probe']).toHaveBeenCalledTimes(3)

    await vi.advanceTimersByTimeAsync(900)
    await flushPromises()

    expect(w.text()).toContain('Matched 2')
    expect(w.text()).toContain('Mismatched 1')
    expect(w.text()).toContain('gpt-5.6-luna')
    expect(w.text()).toContain('99.1%')
    expect(w.emitted('changed')?.length).toBe(1)
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('2 matched, 1 mismatched'), 'warning')

    // Quick-select abnormal picks only the mismatched row.
    await w.get('[data-testid="mc-modal-select-abnormal"]').trigger('click')
    expect(w.text()).toContain('Selected 1')
  })

  it('cancels in-flight probes on Stop and warns when an account has no native protocol', async () => {
    vi.useFakeTimers()
    const routes = {
      'GET /catalog': () => ({
        groups: [],
        accounts: [
          codexAccount(109, 'codex-team-02', ['gpt-6.3-astra']),
          { ...codexAccount(40, 'no-native', []), native_protocols: [] }
        ]
      }),
      'GET /results': () => ({ stats: { total: 0, matched: 0, mismatched: 0, low_confidence: 0, insufficient: 0, pending: 0, running: 0, error: 0 }, items: [], page: { page: 1, page_size: 200, total: 0 } }),
      'POST /probe': vi.fn(() => ({
        id: 55,
        account_id: 109,
        model: 'gpt-6.3-astra',
        verifier: 'ikale',
        protocol: 'openai.responses',
        state: 'running',
        latency_ms: 0,
        top_model: '',
        top_probability: 0,
        probability_status: '',
        top_candidates: [],
        valid_samples: 0,
        reference_built_at: '',
        message: ''
      })),
      'GET /probes': vi.fn(() => ({ items: [] })),
      'POST /probe/cancel': vi.fn(() => ({ canceled: 1 }))
    }

    const { host } = fixtureHost(routes)
    const { setHost } = await import('./host')
    setHost(host)
    const ModelCheckModal = (await import('./ModelCheckModal.vue')).default

    const w = mount(ModelCheckModal, {
      props: { open: true, account: { id: 109, name: 'codex-team-02' } },
      global: { stubs: { ...stubs, teleport: true } }
    })
    await flushPromises()

    await w.get('[data-testid="mc-modal-run-all"]').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('Checking 1')

    await w.get('[data-testid="mc-modal-stop"]').trigger('click')
    await flushPromises()
    expect(routes['POST /probe/cancel']).toHaveBeenCalledWith({ account_id: 109, ids: [55] })
    expect(w.text()).toContain('Stopped 1')

    // Switch to an account without a native chat protocol.
    await w.setProps({ account: { id: 40, name: 'no-native' } })
    await flushPromises()
    expect(w.find('[data-testid="mc-modal-no-native"]').exists()).toBe(true)
  })
})
