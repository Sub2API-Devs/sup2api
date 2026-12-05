<script setup lang="ts">
// 协议绑定与转换 (prototype of the merged protocol card): which protocols the
// account opens and for which models, then the per-model matrix of the open
// ones; JSON shows the three saved fields. Replaces the declared, extra and
// per-model cards.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SCard, SField, SHint, SSegmented, STextarea } from '@sub2api/ui'
import ProtocolIssues from './ProtocolIssues.vue'
import ProtocolScopeList from './ProtocolScopeList.vue'
import ScopedProtocolMatrix from './ScopedProtocolMatrix.vue'
import type { ProtocolEditor, RulesView } from './useProtocolEdit'
import { useProtocolScope } from './useProtocolScope'

const props = defineProps<{ editor: ProtocolEditor; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const { view, text, textProblem, issues } = props.editor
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
    <div v-if="view !== 'json'" class="space-y-5">
      <ProtocolScopeList :editor="editor" :scope="scope" :disabled="disabled" />
      <section class="space-y-2">
        <h4 class="text-xs font-semibold text-fg">{{ t('accounts.protocols.scope.perModel') }}</h4>
        <SHint v-if="!scope.shown.value.length" size="xs">{{ t('accounts.protocols.scope.noneOpen') }}</SHint>
        <ScopedProtocolMatrix v-else :editor="editor" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled" />
      </section>
    </div>
    <SField v-else :error="textError">
      <STextarea v-model="text" mono :rows="12" :disabled="disabled" @blur="editor.syncText()" />
      <template #hint>{{ t('accounts.protocols.rules.jsonHint') }}</template>
    </SField>
    <ProtocolIssues :issues="issues" class="mt-3" />
  </SCard>
</template>
