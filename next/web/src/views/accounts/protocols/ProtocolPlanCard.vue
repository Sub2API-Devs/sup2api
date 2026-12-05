<script setup lang="ts">
// 协议绑定与转换 (prototype of one protocol card): the native protocols,
// passed through and all open by default, then the conversions the account
// opens, none until one is added. JSON shows the three saved fields.
// Replaces the declared, extra and per-model cards.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SCard, SDropdown, SField, SLink, SSegmented, STextarea, type MenuAction } from '@sub2api/ui'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ConversionRow from './ConversionRow.vue'
import NativeProtocolChips from './NativeProtocolChips.vue'
import ProtocolIssues from './ProtocolIssues.vue'
import type { ProtocolEditor, RulesView } from './useProtocolEdit'
import { useProtocolScope } from './useProtocolScope'

const props = defineProps<{ editor: ProtocolEditor; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const { view, text, textProblem, issues } = props.editor
const scope = useProtocolScope(props.editor)

const views = computed(() => [
  { value: 'matrix', label: t('accounts.editorUi.visualEdit') },
  { value: 'json', label: 'JSON' }
])
const textError = computed(() => (textProblem.value ? t(`accounts.protocols.rules.jsonProblems.${textProblem.value.problem}`, { model: textProblem.value.model ?? '' }) : ''))

const offer = (c: ProtocolColumn) => `${labels.columnName(c)} → ${labels.targetName(c)} · ${t(`accounts.conversion.grades.${c.grade}`)}`
/** The conversions to add, the plugin's suggestions first. */
const addable = computed<MenuAction[]>(() => [...scope.addable.value].sort((a, b) => Number(!!b.conversion?.suggested) - Number(!!a.conversion?.suggested)).map(c => ({ key: c.key, label: offer(c) })))
const suggested = computed(() => scope.addable.value.filter(c => c.conversion?.suggested))
const add = (key: string) => scope.setScope(props.editor.columns.value.cross.find(c => c.key === key)!, 'all')
</script>

<template>
  <SCard :title="t('accounts.protocols.scope.title')" data-testid="protocol-plan">
    <template #actions>
      <SSegmented size="sm" :options="views" :model-value="view === 'json' ? 'json' : 'matrix'" :aria-label="t('accounts.protocols.scope.title')" @update:model-value="editor.setView($event as RulesView)" />
    </template>
    <div v-if="view !== 'json'" class="space-y-6">
      <NativeProtocolChips :editor="editor" :scope="scope" :disabled="disabled" />
      <section class="space-y-2" data-testid="conversions">
        <header class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
          <div class="flex flex-wrap items-baseline gap-x-3">
            <h4 class="text-sm font-semibold text-fg">{{ t('accounts.protocols.scope.convert') }}</h4>
            <span class="text-xs text-fg-subtle">{{ t('accounts.protocols.scope.convertHint') }}</span>
          </div>
          <SDropdown v-if="addable.length" :actions="addable" :label="t('accounts.protocols.scope.add')" width="26rem" :disabled="disabled" @select="add" />
        </header>
        <ul v-if="scope.conversions.value.length" class="divide-y divide-line rounded-xl border border-line">
          <ConversionRow v-for="c in scope.conversions.value" :key="c.key" :column="c" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled" />
        </ul>
        <div v-else class="rounded-xl border border-dashed border-line px-4 py-5 text-center text-sm text-fg-subtle" data-testid="conversions-empty">
          {{ t('accounts.protocols.scope.empty') }}
          <p v-if="suggested.length" class="mt-1 text-xs">
            {{ t('accounts.protocols.scope.suggest', { names: suggested.map(c => labels.columnName(c)).join('、') }) }}
            <SLink as="button" class="ms-1" :disabled="disabled" @click="suggested.forEach(c => scope.setScope(c, 'all'))">{{ t('accounts.protocols.scope.enable') }}</SLink>
          </p>
        </div>
      </section>
    </div>
    <SField v-else :error="textError">
      <STextarea v-model="text" mono :rows="12" :disabled="disabled" @blur="editor.syncText()" />
      <template #hint>{{ t('accounts.protocols.rules.jsonHint') }}</template>
    </SField>
    <ProtocolIssues :issues="issues" class="mt-3" />
  </SCard>
</template>
