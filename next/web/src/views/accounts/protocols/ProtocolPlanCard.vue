<script setup lang="ts">
// 协议绑定与转换 (prototype of one protocol card): a block per native
// protocol, passed through and open for all models by default, with the
// protocols converted into it nested under it; each can be limited to chosen
// models. JSON shows the three saved fields. Replaces the declared, extra
// and per-model cards.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SCard, SField, SSegmented, STextarea } from '@sub2api/ui'
import NativeProtocolGroup from './NativeProtocolGroup.vue'
import ProtocolIssues from './ProtocolIssues.vue'
import type { ProtocolEditor, RulesView } from './useProtocolEdit'
import { useProtocolScope } from './useProtocolScope'

const props = defineProps<{ editor: ProtocolEditor; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const { columns, view, text, textProblem, issues } = props.editor
const scope = useProtocolScope(props.editor, () => props.models)

const views = computed(() => [
  { value: 'matrix', label: t('accounts.editorUi.visualEdit') },
  { value: 'json', label: 'JSON' }
])
const textError = computed(() => (textProblem.value ? t(`accounts.protocols.rules.jsonProblems.${textProblem.value.problem}`, { model: textProblem.value.model ?? '' }) : ''))
</script>

<template>
  <SCard :title="t('accounts.protocols.scope.title')" :subtitle="t('accounts.protocols.scope.subtitle')" data-testid="protocol-plan">
    <template #actions>
      <SSegmented size="sm" :options="views" :model-value="view === 'json' ? 'json' : 'matrix'" :aria-label="t('accounts.protocols.scope.title')" @update:model-value="editor.setView($event as RulesView)" />
    </template>
    <div v-if="view !== 'json'">
      <ul class="divide-y divide-line rounded-xl border border-line">
        <NativeProtocolGroup v-for="c in columns.own" :key="c.key" :column="c" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled" />
      </ul>
    </div>
    <SField v-else :error="textError">
      <STextarea v-model="text" mono :rows="12" :disabled="disabled" @blur="editor.syncText()" />
      <template #hint>{{ t('accounts.protocols.rules.jsonHint') }}</template>
    </SField>
    <ProtocolIssues :issues="issues" class="mt-3" />
  </SCard>
</template>
