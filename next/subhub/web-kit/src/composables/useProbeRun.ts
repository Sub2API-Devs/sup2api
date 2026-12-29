import { onBeforeUnmount, ref, type Ref } from 'vue'
import { HubApiError } from '../api/createClient'
import { runPool } from '../utils/pool'

export type ProbeState = 'queued' | 'running' | 'success' | 'failed' | 'stopped'

export interface ProbeResult {
  ok: boolean
  status_code?: number
  error_code?: string
}

/** One model tested on one account. */
export interface Probe<Account, Result> {
  key: string
  account: Account
  model: string
  state: ProbeState
  result?: Result
  /** Kept as thrown, so its text follows a language switch. */
  error?: unknown
}

export interface ProbeRunOptions {
  /** How many accounts are tested side by side. */
  concurrency: number
  onCompleted: () => void
}

/** Trims model names and drops empty and repeated ones. */
export const normalizeModels = (models: readonly string[]): string[] => [...new Set(models.map((m) => m.trim()).filter(Boolean))]

/** The HTTP status of a failed or answered probe. */
export function probeStatusCode(probe: Probe<unknown, ProbeResult>): number | undefined {
  return (probe.error instanceof HubApiError ? probe.error.status : probe.result?.status_code) || undefined
}

export function probeErrorCode(probe: Probe<unknown, ProbeResult>): string {
  return probe.error instanceof HubApiError ? probe.error.code : (probe.result?.error_code ?? '')
}

/** Tests models on accounts: accounts run side by side, the models of one account one after another. */
export function useProbeRun<Account extends { id: number }, Result extends ProbeResult>({ concurrency, onCompleted }: ProbeRunOptions) {
  type Row = Probe<Account, Result>

  const probes = ref([]) as Ref<Row[]>
  const running = ref(false)
  const stopping = ref(false)

  /** Answers of a run that was closed or replaced are dropped. */
  let currentRun = 0

  function reset(): void {
    currentRun += 1
    running.value = false
    stopping.value = false
    probes.value = []
  }
  onBeforeUnmount(reset)

  const count = (state: ProbeState): number => probes.value.filter((probe) => probe.state === state).length

  async function start(accounts: Account[], models: string[], send: (account: Account, model: string) => Promise<Result>): Promise<void> {
    reset()
    const run = currentRun
    probes.value = accounts.flatMap((account) =>
      models.map((model): Row => ({ key: `${account.id}:${model}`, account, model, state: 'queued' }))
    )
    running.value = true
    await runPool(accounts, concurrency, async ({ id }) => {
      for (const probe of probes.value.filter(({ account }) => account.id === id)) {
        if (run !== currentRun) return
        if (probe.state !== 'queued') continue
        probe.state = 'running'
        try {
          const result = await send(probe.account, probe.model)
          if (run !== currentRun) return
          probe.result = result
          probe.state = result.ok ? 'success' : 'failed'
        } catch (error) {
          if (run !== currentRun) return
          probe.error = error
          probe.state = 'failed'
        }
      }
    })
    if (run !== currentRun) return
    running.value = false
    stopping.value = false
    onCompleted()
  }

  /** Skips what has not started; requests already on their way finish. */
  function stop(): void {
    stopping.value = true
    for (const probe of probes.value) {
      if (probe.state === 'queued') probe.state = 'stopped'
    }
  }

  return { probes, running, stopping, count, start, stop, reset }
}
