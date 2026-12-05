<script setup lang="ts">
// 协议 of the account editor (DESIGN-2026-12-05-PROTOCOL-FLOW §2): a flow per
// exit (a native protocol, passed through and ticked by default) with the
// protocols converted into it; the models are chosen on the exit. A
// conversion into no exit of the type is listed below, only to tick or
// untick. JSON shows the flow by exit (flowJSON).
// The findings (protocolBinding.bindingIssues) and the server's errors of the
// three fields show under it.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SAlert, SCard, SField, SHint, SSegmented, STextarea } from '@sub2api/ui'
import { extraProtocolsErrorTexts, protocolsErrorTexts, ruleErrors } from '../editorErrors'
import { modelProtocolRules, unknownOwnProtocols } from './protocolBinding'
import ProtocolIssues from './ProtocolIssues.vue'
import { FLOW_COLUMNS } from './flowLayout'
import FlowEntry from './FlowEntry.vue'
import ProtocolFlow from './ProtocolFlow.vue'
import UnknownProtocolChips from './UnknownProtocolChips.vue'
import type { ProtocolEditor, RulesView } from './useProtocolEdit'
import { useProtocolScope } from './useProtocolScope'

const props = defineProps<{
  editor: ProtocolEditor
  /** The account's model list: the models a protocol can be limited to. */
  models: string[]
  mapping?: Record<string, string>
  /** Server field errors of the whole form. */
  errors: Record<string, string>
  disabled?: boolean
}>()
const { t } = useI18n()
const { columns, protocols, rules, staleExtra, view, text, textProblem, issues } = props.editor
/** Opened ids the type does not declare (its endpoint is gone): they can only be removed. */
const unknownOwn = computed(() => unknownOwnProtocols(protocols.value, columns.value))
const scope = useProtocolScope(props.editor, () => props.models)

const views = computed(() => (['visual', 'json'] as RulesView[]).map(value => ({ value, label: t(`accounts.protocols.scope.views.${value}`) })))
/** The entry form the JSON hint shows, passed in: braces in a message are placeholders. */
const JSON_ENTRY = { entry: '{"protocol": "…", "models": […]}' }
const textError = computed(() => { const p = textProblem.value; return p ? t(`accounts.protocols.scope.json.problems.${p.problem}`, { protocol: 'protocol' in p ? p.protocol : '' }) : '' })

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
  <SCard :title="t('accounts.protocols.scope.title')" :subtitle="t('accounts.protocols.scope.subtitle')" data-testid="protocols-card">
    <template #actions>
      <SSegmented size="sm" :options="views" :model-value="view" :aria-label="t('accounts.protocols.scope.title')" data-testid="protocols-view" @update:model-value="editor.setView($event as RulesView)" />
    </template>
    <div v-if="view === 'visual'" class="space-y-3">
      <div class="hidden border border-transparent px-3 text-xs font-medium text-fg-subtle sm:grid" :style="{ gridTemplateColumns: FLOW_COLUMNS }" data-testid="protocol-flow-head">
        <span>{{ t('accounts.protocols.scope.flow.entries') }}</span><span /><span class="text-center">{{ t('accounts.protocols.scope.flow.hub') }}</span><span /><span>{{ t('accounts.protocols.scope.flow.exits') }}</span>
      </div>
      <ProtocolFlow v-for="n in columns.own" :key="n.key" :exit="n" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled" />
      <div v-if="scope.orphans.value.length" class="space-y-2 rounded-xl border border-line p-3 sm:max-w-[24rem]" data-testid="protocol-orphans">
        <FlowEntry v-for="c in scope.orphans.value" :key="c.key" :column="c" :on="scope.scopeOf(c) !== 'off'" :disabled="disabled" @tick="scope.tickEntry(c, $event)" />
      </div>
      <SAlert v-if="unknownOwn.length" tone="warning" dense data-testid="protocols-unknown">
        <span class="flex flex-wrap items-center gap-1.5">{{ t('accounts.protocols.own.unknown') }}<UnknownProtocolChips :ids="unknownOwn" :disabled="disabled" @remove="editor.removeOwn" /></span>
      </SAlert>
      <SAlert v-if="staleExtra.length" tone="warning" dense data-testid="protocols-stale">
        <span class="flex flex-wrap items-center gap-1.5">{{ t('accounts.protocols.extra.stale') }}<UnknownProtocolChips :ids="staleExtra" :disabled="disabled" @remove="editor.removeExtra" /></span>
      </SAlert>
    </div>
    <SField v-else :error="textError">
      <STextarea v-model="text" mono :rows="12" :disabled="disabled" data-testid="protocols-json" @blur="editor.syncText()" />
      <template #hint>{{ t('accounts.protocols.scope.json.hint', JSON_ENTRY) }}</template>
    </SField>
    <div v-if="issues.length || serverLines.length" class="mt-3 space-y-1">
      <ProtocolIssues :issues="issues" />
      <SHint v-for="line in serverLines" :key="line" tone="danger" size="xs" data-testid="protocols-error">{{ line }}</SHint>
    </div>
  </SCard>
</template>
