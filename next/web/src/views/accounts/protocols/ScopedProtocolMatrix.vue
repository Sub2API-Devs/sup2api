<script setup lang="ts">
// 按模型调整 of the merged protocol card (prototype): a row per model of the
// account (and per model that only has a rule), a column per open protocol
// only. A row without a rule shows, faded, what the settings above give it;
// ticking a cell sets the model apart, "reset" drops its rule. There is no
// "other models" row: the settings above are it. Too many columns for the
// width, or a phone, give one line of chips per model instead.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton, SCheckbox, SHint, SInput, SLink, SSwitch } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import { columnState, matrixModels, protocolsOf, REST, type ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ModelProtocolChipRows from './ModelProtocolChipRows.vue'
import { useFitsTable } from './useFitsTable'
import type { ProtocolEditor } from './useProtocolEdit'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ editor: ProtocolEditor; scope: ProtocolScope; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const { rules } = props.editor

/** Models added here to set apart on an account serving any model; they have no rule until a cell is ticked. */
const added = ref<string[]>([])
const draft = ref('')
const query = ref('')
const onlyExplicit = ref(false)
const all = computed(() => matrixModels([...props.models, ...added.value], rules.value))
const explicit = computed(() => all.value.filter(m => m in rules.value))
const matched = computed(() => (onlyExplicit.value ? explicit.value : all.value).filter(m => m.toLowerCase().includes(query.value.trim().toLowerCase())))
/** A long list starts folded to its first rows; a model set apart always shows, where it is, so a tick never moves a row. */
const FOLDED = 8
const expanded = ref(false)
const folded = computed(() => !expanded.value && !query.value && matched.value.length > FOLDED)
const rows = computed(() => (folded.value ? matched.value.filter((m, i) => i < FOLDED || m in rules.value) : matched.value))
const columns = computed(() => props.scope.shown.value)
const own = computed(() => columns.value.filter(c => c.via === 'native'))
const cross = computed(() => columns.value.filter(c => c.via === 'converted'))

const root = ref<HTMLElement>()
const fits = useFitsTable(root, () => columns.value.length)
const on = (model: string, c: ProtocolColumn) => columnState(protocolsOf(rules.value, model, props.scope.base.value), c) === 'on'
const edge = (c: ProtocolColumn) => (c === cross.value[0] && own.value.length ? 'border-l-2 border-line' : '')

function add() {
  const m = draft.value.trim()
  if (m && m !== REST && !all.value.includes(m)) added.value = [...added.value, m]
  draft.value = ''
}
</script>

<template>
  <div ref="root" class="space-y-2" data-testid="scoped-matrix">
    <div v-if="all.length > 6" class="flex flex-wrap items-center gap-2">
      <SInput v-model="query" size="sm" class="w-56 max-w-full" :placeholder="t('accounts.protocols.scope.search')" />
      <SSwitch v-model="onlyExplicit" size="sm" :label="t('accounts.protocols.scope.onlyExplicit', { n: explicit.length })" />
    </div>
    <SHint v-if="!models.length" size="xs">{{ t('accounts.protocols.scope.noModels') }}</SHint>

    <table v-if="fits && rows.length" class="w-full border-collapse overflow-hidden rounded-xl text-sm ring-1 ring-line">
      <thead>
        <tr class="bg-surface-2 text-xs">
          <th />
          <th v-if="own.length" :colspan="own.length" class="px-2 pt-2 text-center font-medium text-primary-600 dark:text-primary-300">{{ t('accounts.protocols.scope.bind') }}</th>
          <th v-if="cross.length" :colspan="cross.length" class="border-l-2 border-line px-2 pt-2 text-center font-medium text-warning-600 dark:text-warning-400">{{ t('accounts.protocols.scope.convert') }}</th>
          <th />
        </tr>
        <tr class="border-b border-line bg-surface-2">
          <th scope="col" class="px-3 py-2 text-left text-xs font-medium text-fg-subtle">{{ t('accounts.protocols.rules.model') }}</th>
          <th v-for="c in columns" :key="c.key" scope="col" class="px-1.5 py-2 text-center align-bottom text-xs font-medium text-fg-subtle" :class="edge(c)" :data-protocol="c.key">
            <span class="block leading-tight">{{ labels.columnName(c) }}</span>
            <span class="mt-1 flex items-center justify-center gap-1 text-xxs font-normal">
              <ConversionGradeBadge v-if="c.via === 'converted'" :grade="c.grade" size="xs" />
              <span :class="scope.scopeOf(c) === 'some' ? 'text-warning-600 dark:text-warning-400' : ''">{{ t(`accounts.protocols.scope.${scope.scopeOf(c)}`) }}</span>
            </span>
          </th>
          <th />
        </tr>
      </thead>
      <tbody>
        <tr v-for="model in rows" :key="model" class="border-t border-line first:border-t-0" :data-model="model">
          <th scope="row" class="max-w-[15rem] px-3 py-2 text-left font-normal">
            <span class="block truncate font-mono text-xs" :title="model">{{ model }}</span>
            <span v-if="mapping?.[model]" class="block truncate text-xxs text-fg-subtle">{{ t('accounts.editorUi.mappedTo', { model: mapping[model] }) }}</span>
          </th>
          <td v-for="c in columns" :key="c.key" class="px-1.5 py-2 text-center" :class="edge(c)">
            <SCheckbox bare size="xs" :class="model in rules ? '' : 'opacity-40 grayscale'" :model-value="on(model, c)" :disabled="disabled" :aria-label="t('accounts.protocols.rules.cell', { model, protocol: labels.columnName(c) })" @update:model-value="scope.toggle(model, c)" />
          </td>
          <td class="whitespace-nowrap px-2 py-2 text-right text-xs text-fg-subtle">
            <SButton v-if="model in rules" size="xs" variant="ghost" :disabled="disabled" @click="scope.reset([model])">{{ t('accounts.protocols.scope.reset') }}</SButton>
            <template v-else>{{ t('accounts.protocols.scope.follows') }}</template>
          </td>
        </tr>
      </tbody>
    </table>
    <ModelProtocolChipRows v-else-if="rows.length" :editor="editor" :scope="scope" :rows="rows" :columns="columns" :mapping="mapping" :disabled="disabled" />

    <SLink v-if="folded || expanded" as="button" class="text-xs" @click="expanded = !expanded">{{ expanded ? t('accounts.protocols.scope.fold') : t('accounts.protocols.scope.unfold', { n: matched.length - rows.length }) }}</SLink>
    <div class="flex flex-wrap items-center gap-2">
      <SInput v-if="!models.length" v-model="draft" size="sm" class="w-72 max-w-full" :placeholder="t('accounts.protocols.scope.addModel')" @keydown.enter.prevent="add" />
      <SHint size="xs" class="min-w-0 flex-1">{{ t('accounts.protocols.scope.perModelHint') }}</SHint>
      <SButton size="xs" variant="ghost" :disabled="disabled || !explicit.length" @click="scope.reset(explicit)">{{ t('accounts.protocols.scope.resetAll') }}</SButton>
    </div>
  </div>
</template>
