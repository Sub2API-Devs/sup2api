// How many accounts each choice of the type filter lists: GET
// /accounts/type-counts with the list's other filters (the type filter itself,
// plugin_key and type, is left out, CONTRACTS §145), so a picked type still
// shows the counts of the others. Read again whenever the list loads (a filter
// change, the auto refresh, a reload after an edit); the answer of an older
// request is dropped. A failed read clears the counts without a message: the
// filter works without them.
import { computed, ref, watch, type WatchSource } from 'vue'
import { api } from '@sub2api/host'
import { typeKey } from './accountTypes'

export interface TypeCount {
  plugin_key: string
  type: string
  count: number
}

export interface TypeCounts {
  items: TypeCount[]
  total: number
}

/** The list's query of the counts: every filter set, except the type filter's own. */
export function typeCountsQuery(filters: Record<string, string>): Record<string, string> {
  return Object.fromEntries(Object.entries(filters).filter(([key, value]) => value !== '' && key !== 'plugin_key' && key !== 'type'))
}

export function useAccountTypeCounts(filters: Record<string, string>, loaded: WatchSource<unknown>) {
  const data = ref<TypeCounts | null>(null)
  let seq = 0
  async function reload() {
    const mine = ++seq
    try {
      const res = await api.get<TypeCounts>('/accounts/type-counts', typeCountsQuery(filters))
      if (mine === seq) data.value = res && Array.isArray(res.items) ? res : null
    } catch {
      if (mine === seq) data.value = null
    }
  }
  watch(loaded, () => void reload(), { immediate: true })

  const byKey = computed(() => {
    const out = new Map<string, number>()
    for (const it of data.value?.items ?? []) {
      out.set(typeKey(it.plugin_key, it.type), it.count)
      out.set(it.plugin_key, (out.get(it.plugin_key) ?? 0) + it.count)
    }
    return out
  })
  /** The count of a choice ("plugin" or "plugin/type"): 0 when none matched, undefined while unknown. */
  const count = (value: string): number | undefined => (data.value ? byKey.value.get(value) ?? 0 : undefined)
  const total = computed(() => data.value?.total)
  return { data, count, total, reload }
}
