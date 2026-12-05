<script setup lang="ts">
// What a conversion row says under its name: who converts, when a plugin
// does (the core's own converter needs no line), and what it cannot carry,
// the first point shown and the rest folded.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SDisclosure, SLink } from '@sub2api/ui'
import type { ConverterProvider, SelectableProtocol } from '@/api/types'
import { lt } from '@/i18n'
import { usePluginStore } from '@/stores/plugins'

const props = defineProps<{ conversion: SelectableProtocol }>()
const { t } = useI18n()
const plugins = usePluginStore()

const CORE = 'core'
const sides = computed(() => (['inbound', 'outbound'] as const).map(side => ({ side, provider: props.conversion[side] })).filter(s => s.provider && s.provider.provider !== CORE))
const pluginName = (p: ConverterProvider) => `${lt(plugins.plugin(p.provider)?.name) || p.provider}${p.version ? ` v${p.version}` : ''}`
const hints = computed(() => props.conversion.lossy_hints)
</script>

<template>
  <div v-if="sides.length || hints.length" class="space-y-0.5 text-xs" data-testid="conversion-notes">
    <p v-if="sides.length" class="text-fg-subtle">
      {{ t('accounts.protocols.extra.converter') }}
      <span v-for="(s, i) in sides" :key="s.side"><template v-if="i"> · </template>{{ t(`accounts.protocols.extra.${s.side}`) }} <SLink :to="`/plugins/${encodeURIComponent(s.provider.provider)}`">{{ pluginName(s.provider) }}</SLink></span>
    </p>
    <div v-if="hints.length" class="text-warning-600 dark:text-warning-400">
      <p>{{ t('accounts.protocols.extra.lossy', { hint: hints[0] }) }}</p>
      <SDisclosure v-if="hints.length > 1" :label="t('accounts.protocols.extra.lossyMore', { n: hints.length - 1 })">
        <ul class="list-disc space-y-0.5 pl-4">
          <li v-for="hint in hints.slice(1)" :key="hint">{{ hint }}</li>
        </ul>
      </SDisclosure>
    </div>
  </div>
</template>
