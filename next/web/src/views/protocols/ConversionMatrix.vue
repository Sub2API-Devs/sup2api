<script setup lang="ts">
// The conversions in effect (design #25 §UB.2.4): a row per client
// protocol, a column per protocol accounts declare, the grade in each cell
// that converts. Read only. A conversion stays within what a request
// carries (its domain: chat, images, embeddings, ...), so there is a table
// per domain of the client protocols, titled when there is more than one.
// On a phone the cells are listed by client protocol instead of a table too
// wide to read.
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SEmpty, SSpinner, useViewport } from '@sub2api/ui'
import type { ProtocolMatrix } from '@/api/types'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import FormConversionBadge from '@/components/FormConversionBadge.vue'
import { notifyError } from '@/utils/errors'
import { byDomain, useDomainName } from '@/views/accounts/protocols/protocolDomains'
import { useProtocolLabels } from '@/views/accounts/protocols/protocolLabels'
import { useProviderNames } from './providerNames'

type Cell = ProtocolMatrix['cells'][number]

const { t } = useI18n()
const { compact } = useViewport()
const { protocolName } = useProtocolLabels()
const domainName = useDomainName()
const names = useProviderNames()

const matrix = ref<ProtocolMatrix>({ protocols: [], cells: [] })
const loading = ref(false)

/** The protocols on an axis, in the server's order: only those with a cell (of the given clients, for the upstream axis). */
const axis = (side: 'client' | 'upstream', of?: string[]) =>
  matrix.value.protocols.filter((p) => matrix.value.cells.some((c) => c[side] === p && (!of || of.includes(c.client))))
const clients = computed(() => axis('client'))
/** The domain of a client protocol: its cells', else the list beside the protocols. */
const domainOf = (p: string) => matrix.value.cells.find((c) => c.client === p)?.domain || matrix.value.domains?.find((d) => d.protocol === p)?.domain
/** A table per domain of the client protocols, each with the upstreams its clients convert to. */
const sections = computed(() => byDomain(clients.value, domainOf).map((g) => ({ domain: g.domain, clients: g.items, upstreams: axis('upstream', g.items) })))
const cells = computed(() => new Map(matrix.value.cells.map((c) => [`${c.client}\n${c.upstream}`, c])))
const cell = (client: string, upstream: string) => cells.value.get(`${client}\n${upstream}`)
const sides = (c: Cell) => t('protocols.matrix.sides', { inbound: names.providerName(c.inbound_provider), outbound: names.providerName(c.outbound_provider) })
const rowsOf = (client: string) => matrix.value.cells.filter((c) => c.client === client)

async function load() {
  loading.value = true
  try {
    matrix.value = await api.get<ProtocolMatrix>('/protocols/matrix')
  } catch (e) {
    notifyError(e)
  } finally {
    loading.value = false
  }
}
onMounted(load)
defineExpose({ reload: load })
</script>

<template>
  <div data-testid="conversion-matrix">
    <div v-if="loading && !matrix.cells.length" class="flex justify-center py-12"><SSpinner /></div>
    <SEmpty v-else-if="!matrix.cells.length" :text="t('protocols.matrix.empty')" />
    <template v-else>
    <section v-for="sec in sections" :key="sec.domain" class="mb-4 last:mb-0" :data-domain="sec.domain">
      <h3 v-if="sections.length > 1" class="mb-2 text-sm font-semibold text-fg-muted" data-testid="matrix-domain">{{ domainName(sec.domain) }}</h3>
      <ul v-if="compact" class="flex flex-col gap-3">
        <li v-for="client in sec.clients" :key="client" class="rounded-xl border border-line p-3">
          <div class="font-medium">{{ protocolName(client) }}</div>
          <div class="font-mono text-xs text-fg-subtle">{{ client }}</div>
          <ul class="mt-2 flex flex-col gap-1.5">
            <li v-for="c in rowsOf(client)" :key="c.upstream" class="flex items-center justify-between gap-2 text-sm">
              <span class="min-w-0 truncate" :title="sides(c)">→ {{ protocolName(c.upstream) }}</span>
              <span class="flex shrink-0 items-center gap-1">
                <FormConversionBadge v-if="c.kind === 'form'" size="xs" />
                <ConversionGradeBadge :grade="c.grade" size="xs" />
              </span>
            </li>
          </ul>
        </li>
      </ul>
      <div v-else class="overflow-x-auto rounded-xl border border-line">
        <table class="w-full border-collapse text-sm">
          <thead>
            <tr class="bg-surface-2">
              <th scope="col" class="sticky left-0 z-[1] min-w-[11rem] bg-surface-2 px-3 py-2 text-left font-medium text-fg-subtle">
                {{ t('protocols.matrix.client') }} ↓ · {{ t('protocols.matrix.upstream') }} →
              </th>
              <th v-for="u in sec.upstreams" :key="u" scope="col" class="whitespace-nowrap px-3 py-2 text-center font-medium" :title="u">{{ protocolName(u) }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="client in sec.clients" :key="client" class="border-t border-line">
              <th scope="row" class="sticky left-0 z-[1] bg-surface px-3 py-2 text-left font-normal">
                <div>{{ protocolName(client) }}</div>
                <div class="font-mono text-xs text-fg-subtle">{{ client }}</div>
              </th>
              <td v-for="u in sec.upstreams" :key="u" class="px-3 py-2 text-center" :data-testid="`matrix-${client}-${u}`">
                <span v-if="cell(client, u)" class="inline-flex items-center gap-1" :title="sides(cell(client, u)!)"
                  ><FormConversionBadge v-if="cell(client, u)!.kind === 'form'" size="xs" /><ConversionGradeBadge :grade="cell(client, u)!.grade" size="xs"
                /></span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    </template>
  </div>
</template>
