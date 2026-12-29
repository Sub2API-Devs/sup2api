import { reactive } from 'vue'
import { createAccountsList } from '@subhub/web-kit'
import { fetchAccounts, fetchOverview, revealAccountKey, rotateAccountKey } from '@/api/hub'
import type { GrokAccount } from '@/api/types'

export type RowAction = 'test' | 'usage' | 'reveal' | 'rotate'

export const busyKey = (action: RowAction, id: number): string => `${action}:${id}`

/** State of the accounts page. */
export function createHubStore() {
  const list = createAccountsList({ fetchOverview, fetchAccounts })
  const busyMap = reactive<Record<string, boolean>>({})
  const keyDialog = reactive({ visible: false, rotated: false, account: null as GrokAccount | null, apiKey: '' })

  /** Marks one action of a row as running while the task lasts. */
  async function withBusy<T>(action: RowAction, id: number, task: () => Promise<T>): Promise<T> {
    const key = busyKey(action, id)
    busyMap[key] = true
    try {
      return await task()
    } finally {
      busyMap[key] = false
    }
  }

  function openKeyDialog(account: GrokAccount, apiKey: string, rotated: boolean): void {
    Object.assign(keyDialog, { visible: Boolean(apiKey), rotated, account, apiKey })
  }

  /** Forgets the key as soon as its dialog closes. */
  function closeKeyDialog(): void {
    Object.assign(keyDialog, { visible: false, account: null, apiKey: '' })
  }

  const revealKey = (row: GrokAccount): Promise<string> =>
    withBusy('reveal', row.id, async () => row.account_api_key || (await revealAccountKey(row.id)))

  async function showKey(row: GrokAccount): Promise<void> {
    openKeyDialog(row, await revealKey(row), false)
  }

  async function rotateKey(row: GrokAccount): Promise<void> {
    openKeyDialog(row, await withBusy('rotate', row.id, () => rotateAccountKey(row.id)), true)
    await list.load(true)
  }

  return { ...list, busyMap, keyDialog, withBusy, closeKeyDialog, revealKey, showKey, rotateKey }
}
