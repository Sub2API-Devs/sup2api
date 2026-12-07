<script setup lang="ts">
// 协议 of the account editor (DESIGN-2026-12-05-PROTOCOL-FLOW §2): a flow per
// exit (a native protocol, passed through and ticked by default) with the
// protocols converted into it; the models are chosen on the exit. A new
// account says how many entries it ticked as the plugin suggests, and ticks
// differing from the suggestion can be put back to it. A conversion into no
// exit of the type is listed below, only to tick or untick. JSON shows the
// flow by exit (flowJSON).
// The findings (protocolBinding.bindingIssues) and the server's errors of the
// three fields show under it.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SAlert, SButton, SCard, SField, SHint, SSegmented, STextarea } from '@sub2api/ui'
import { extraProtocolsErrorTexts, protocolsErrorTexts, ruleErrors } from '../editorErrors'
import { modelProtocolRules, unknownOwnProtocols } from './protocolBinding'
import ProtocolIssues from './ProtocolIssues.vue'
import { FLOW_COLUMNS } from './flowLayout'
import FlowEntry from './FlowEntry.vue'
import ProtocolFlow from './ProtocolFlow.vue'
import UnknownProtocolChips from './UnknownProtocolChips.vue'
import type { ProtocolEditor, ProtocolView } from './useProtocolEdit'
import { useProtocolScope } from './useProtocolScope'

const props = defineProps<{
  editor: ProtocolEditor
  mapping?: Record<string, string>
  /** Server field errors of the whole form. */
  errors: Record<string, string>
  disabled?: boolean
}>()
const { t } = useI18n()
const { columns, models, protocols, rules, prefilled, differsFromSuggested, staleExtra, view, text, textProblem, issues } = props.editor
/**
 * Ids the flow has no node for, each only to remove: opened ones the type no
 * longer declares (its endpoint is gone), and ticked ones no converter serves now.
 */
const leftovers = computed(() => [
  { key: 'unknown', text: t('accounts.protocols.own.unknown'), ids: unknownOwnProtocols(protocols.value, columns.value), remove: props.editor.removeOwn },
  { key: 'stale', text: t('accounts.protocols.extra.stale'), ids: staleExtra.value, remove: props.editor.removeExtra }
].filter(w => w.ids.length))
const scope = useProtocolScope(props.editor, () => models.value)

const views = computed(() => (['visual', 'json'] as ProtocolView[]).map(value => ({ value, label: t(`accounts.protocols.card.views.${value}`) })))
/** The entries the JSON hint shows, passed in: braces in a message are placeholders. */
const JSON_FROM = { from: '{"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}' }
const textError = computed(() => { const p = textProblem.value; return p ? t(`accounts.protocols.card.json.problems.${p.problem}`, { protocol: 'protocol' in p ? p.protocol : '' }) : '' })

/** The server's errors of the three fields; an entry's is worded with its models. */
const serverLines = computed(() => {
  const { general, byEntry } = ruleErrors(props.errors)
  const entries = modelProtocolRules(rules.value, columns.value)
  const entryLine = (i: number, message: string) => (entries[i] ? t('accounts.protocols.rules.entryError', { n: i + 1, models: entries[i].models.join(', '), message }) : message)
  const ruleLines = Object.entries(byEntry).flatMap(([i, messages]) => messages.map(m => entryLine(Number(i), m)))
  return [...protocolsErrorTexts(props.errors, protocols.value), ...extraProtocolsErrorTexts(props.errors), ...general, ...ruleLines]
})
</script>

<template>
  <SCard :title="t('accounts.protocols.card.title')" :subtitle="t('accounts.protocols.card.subtitle')" data-testid="protocols-card">
    <template #actions><SSegmented size="sm" :options="views" :model-value="view" :aria-label="t('accounts.protocols.card.title')" data-testid="protocols-view" @update:model-value="editor.setView($event as ProtocolView)" /></template>
    <div v-if="view === 'visual'" class="space-y-3">
      <div v-if="prefilled || differsFromSuggested" class="flex flex-wrap items-center gap-2">
        <SAlert v-if="prefilled" tone="info" dense class="min-w-0 flex-1" data-testid="protocols-prefilled">{{ t('accounts.protocols.card.prefilled', { n: prefilled }) }}</SAlert>
        <SButton v-if="differsFromSuggested" size="xs" variant="ghost" class="ms-auto" :disabled="disabled" data-testid="protocols-reset-suggested" @click="editor.resetToSuggested()">{{ t('accounts.protocols.card.resetSuggested') }}</SButton>
      </div>
      <div class="hidden border border-transparent px-3 text-xs font-medium text-fg-subtle sm:grid" :style="{ gridTemplateColumns: FLOW_COLUMNS }" data-testid="protocol-flow-head">
        <span>{{ t('accounts.protocols.card.flow.entries') }}</span><span /><span class="text-center">{{ t('accounts.protocols.card.flow.hub') }}</span><span /><span>{{ t('accounts.protocols.card.flow.exits') }}</span>
      </div>
      <ProtocolFlow v-for="n in columns.own" :key="n.key" :exit="n" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled" />
      <div v-if="scope.orphans.value.length" class="sm:grid" :style="{ gridTemplateColumns: FLOW_COLUMNS }">
        <div class="space-y-2 rounded-xl border border-line p-3" data-testid="protocol-orphans">
          <FlowEntry v-for="c in scope.orphans.value" :key="c.key" :column="c" :on="scope.isOn(c)" :disabled="disabled" @tick="scope.tickEntry(c, $event)" />
        </div>
      </div>
      <SAlert v-for="w in leftovers" :key="w.key" tone="warning" dense :data-testid="`protocols-${w.key}`">
        <span class="flex flex-wrap items-center gap-1.5">{{ w.text }}<UnknownProtocolChips :ids="w.ids" :disabled="disabled" @remove="w.remove" /></span>
      </SAlert>
    </div>
    <SField v-else :error="textError" :hint="t('accounts.protocols.card.json.hint', JSON_FROM)">
      <STextarea v-model="text" mono :rows="12" :disabled="disabled" data-testid="protocols-json" @blur="editor.syncText()" />
    </SField>
    <div v-if="issues.length || serverLines.length" class="mt-3 space-y-1">
      <ProtocolIssues :issues="issues" />
      <SHint v-for="line in serverLines" :key="line" tone="danger" size="xs" data-testid="protocols-error">{{ line }}</SHint>
    </div>
  </SCard>
</template>
