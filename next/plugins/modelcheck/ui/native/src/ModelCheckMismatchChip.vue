<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { SChip, useAutoRefresh, useViewport } from '@sub2api/ui'
import { fetchMismatched, summaryVersion, useMcHost, type Mismatched } from './host'

// account.list.toolbar slot: "Mismatch N" as a toggle chip that filters the
// account list to the accounts with a mismatched model (setIds) and back.
// `ids` is the set the core holds (other plugins' sets narrow it too);
// pressed while it is the one this chip set. Refreshed every 30 s. Without
// account:read the chip never asks (it covers every account) and stays hidden.
const props = defineProps<{ ids: number[] | null; setIds: (ids: number[] | null, label: string) => void }>()
const host = useMcHost()
const t = host.t
const { compact } = useViewport()
const mismatched = ref<Mismatched | null>(null)
const applied = ref('') // the ids this chip set, joined

async function load() {
  if (!host.permissions.has('account:read')) return
  try {
    mismatched.value = await fetchMismatched()
  } catch {
    /* the slot is optional */
  }
}
void load()
watch(summaryVersion, load)
useAutoRefresh(load, 30_000)

const count = computed(() => mismatched.value?.count ?? 0)
const pressed = computed(() => !!props.ids && props.ids.join(',') === applied.value)

function toggle() {
  if (pressed.value) {
    props.setIds(null, '')
    applied.value = ''
    return
  }
  const ids = mismatched.value?.account_ids ?? []
  applied.value = ids.join(',')
  props.setIds(ids, t('chip.label', { n: count.value }))
}
</script>

<template>
  <SChip
    v-if="count > 0 || pressed"
    tone="danger"
    :icon="compact ? undefined : 'shield'"
    :pressed="pressed"
    :title="t('chip.title')"
    data-testid="mc-mismatch-chip"
    @click="toggle"
  >
    {{ t('chip.label', { n: count }) }}
  </SChip>
</template>
