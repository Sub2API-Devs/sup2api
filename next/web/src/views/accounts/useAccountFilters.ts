// The filters of the accounts list over its query (`filters`, useList): the
// switches of the advanced filters, the one type filter (?plugin_key= and
// ?type=, a plugin or one of its types), the status options, how many filters
// are on and clearing them all (`clearIds` clears the plugins' id sets too).
import { computed, ref } from 'vue'
import type { SelectOption } from '@sub2api/ui'
import { activeFilterCount, filterFlag } from '@/composables/useList'
import { i18n } from '@/i18n'
import { accountStatusKeys } from './accountStatus'
import { typeKey } from './accountTypes'

const ADVANCED = ['model', 'owner_id', 'created_by', 'mine', 'subordinates', 'orphaned']

export function useAccountFilters(filters: Record<string, string>, clearIds: () => void) {
  const advancedOpen = ref(ADVANCED.some((key) => !!filters[key]))
  return {
    ...switches(filters),
    ...selectOptions(),
    typeFilter: typeFilterOf(filters),
    advancedOpen,
    // The type filter counts once, whether a plugin or one of its types.
    filterCount: computed(() => activeFilterCount(filters, ['type'])),
    hasAdvanced: computed(() => ADVANCED.some((key) => !!filters[key])),
    reset() {
      for (const key of Object.keys(filters)) filters[key] = ''
      clearIds()
    }
  }
}

/** Only mine, only my team's, and the accounts of disabled or uninstalled plugins (hidden by default; on asks for `orphaned=all`). */
function switches(filters: Record<string, string>) {
  return {
    onlyMine: filterFlag(filters, 'mine'),
    onlySubordinates: filterFlag(filters, 'subordinates'),
    showOrphaned: computed({
      get: () => filters.orphaned === 'all',
      set: (v: boolean) => {
        filters.orphaned = v ? 'all' : ''
      }
    })
  }
}

/**
 * One filter drives both ?plugin_key= and ?type=: "plugin" picks every type of
 * a plugin, "plugin/type" one account type (its identity), '' none.
 */
function typeFilterOf(filters: Record<string, string>) {
  return computed({
    get: () => (filters.plugin_key ? (filters.type ? typeKey(filters.plugin_key, filters.type) : filters.plugin_key) : ''),
    set: (v: string) => {
      const i = v.indexOf('/')
      filters.plugin_key = i < 0 ? v : v.slice(0, i)
      filters.type = i < 0 ? '' : v.slice(i + 1)
    }
  })
}

/** The statuses, "all" first. */
function selectOptions() {
  const { t } = i18n.global
  return {
    statusOptions: computed<SelectOption[]>(() => [{ value: '', label: t('accounts.allStatus') }, ...accountStatusKeys.map((s) => ({ value: s, label: t(`accounts.status.${s}`) }))])
  }
}
