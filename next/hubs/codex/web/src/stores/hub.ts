import { reactive } from 'vue'
import { createAccountsList } from '@subhub/web-kit'
import { fetchAccounts, fetchOverview, rotateAccountKey } from '@/api/hub'
import type { GptAccount } from '@/api/types'

/** State of the accounts page. */
export function createHubStore() {
  const list = createAccountsList({ fetchOverview, fetchAccounts })
  const busyMap = reactive<Record<string, boolean>>({})
  const rotatedKeyDialog = reactive({ visible: false, account: null as GptAccount | null, apiKey: '' })

  /** Forgets the key as soon as its dialog closes. */
  function closeRotatedKeyDialog(): void {
    Object.assign(rotatedKeyDialog, { visible: false, account: null, apiKey: '' })
  }

  async function rotateKey(account: GptAccount): Promise<void> {
    const busyKey = `rotate:${account.id}`
    busyMap[busyKey] = true
    try {
      const { account_api_key: apiKey } = await rotateAccountKey(account.id)
      Object.assign(rotatedKeyDialog, { visible: Boolean(apiKey), account, apiKey })
      await list.load(true)
    } finally {
      busyMap[busyKey] = false
    }
  }

  return { ...list, busyMap, rotatedKeyDialog, closeRotatedKeyDialog, rotateKey }
}
