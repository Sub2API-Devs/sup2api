<script setup lang="ts">
// The type filter of the accounts list: a chip "⊕ Type | <picked>" opening a
// menu (SDropdown) with a search box, "All types" with the total, each plugin
// declaring account types with its icon and count, the types of a plugin that
// declares more than one under it, one pick (checked), and "Clear filter" at
// the end. v-model is the useAccountFilters type filter: '' (none), "plugin"
// or "plugin/type". `count` gives a choice's count (undefined: not known,
// shown as nothing) and `total` the count of "All types".
import { computed, nextTick, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SDropdown, SIcon } from '@sub2api/ui'
import { lt } from '@/i18n'
import PluginAvatar from '@/views/plugins/parts/PluginAvatar.vue'
import { typeKey, useAccountTypes } from './accountTypes'

const props = defineProps<{ modelValue: string; count: (value: string) => number | undefined; total?: number }>()
const emit = defineEmits<{ 'update:modelValue': [value: string] }>()
const { t } = useI18n()
const accountTypes = useAccountTypes()

interface Choice {
  value: string
  label: string
  /** The plugin's name, also matched by the search, on a type row. */
  plugin?: string
  avatar?: { name: string; pluginKey: string; icon?: string; assetBase?: string }
}

const choices = computed<Choice[]>(() =>
  accountTypes.grouped.value.flatMap((g) => {
    const name = lt(g.plugin_name) || g.plugin_key
    const first = g.types[0]
    const plugin: Choice = { value: g.plugin_key, label: name, avatar: { name, pluginKey: g.plugin_key, icon: first?.icon, assetBase: first?.asset_base } }
    const types = g.types.length > 1 ? g.types.map((at) => ({ value: typeKey(at.plugin_key, at.type), label: lt(at.label) || at.type, plugin: name })) : []
    return [plugin, ...types]
  })
)
const query = ref('')
const matches = (text: string | undefined, q: string) => !!text && text.toLocaleLowerCase().includes(q)
/** A plugin row stays while it or one of its types matches; a type row when it or its plugin does. */
const shown = computed(() => {
  const q = query.value.trim().toLocaleLowerCase()
  if (!q) return choices.value
  const hit = (c: Choice) => matches(c.label, q) || matches(c.plugin, q)
  return choices.value.filter((c) => hit(c) || (!c.plugin && choices.value.some((x) => x.value.startsWith(c.value + '/') && hit(x))))
})
const picked = computed(() => {
  const c = choices.value.find((x) => x.value === props.modelValue)
  if (c) return c.plugin ? `${c.plugin} · ${c.label}` : c.label
  return props.modelValue
})

const dropdown = ref<InstanceType<typeof SDropdown>>()
const search = ref<HTMLInputElement>()
function onOpen() {
  query.value = ''
  // After SDropdown has focused its first item (its own nextTick), the search box takes the focus.
  void nextTick(() => nextTick(() => search.value?.focus({ preventScroll: true })))
}
function pick(value: string) {
  emit('update:modelValue', value)
  dropdown.value?.close()
}
/** Enter in the search box picks the first match. */
function pickFirst() {
  const first = shown.value[0]
  if (first) pick(first.value)
}
const countText = (n: number | undefined) => (n === undefined ? '' : String(n))
</script>

<template>
  <SDropdown ref="dropdown" :actions="[]" align="start" width="18rem" @open="onOpen">
    <template #trigger="{ toggle, attrs }">
      <button
        type="button"
        class="btn btn-secondary btn-md gap-2 rounded-full border-dashed px-3"
        :class="modelValue ? 'border-solid' : ''"
        v-bind="attrs"
        data-testid="account-type-filter"
        @click.stop="toggle"
      >
        <SIcon name="plus" class="h-4 w-4 rounded-full border border-current p-px opacity-70" :class="modelValue ? 'rotate-45' : ''" />
        <span>{{ t('accounts.typeFilter.label') }}</span>
        <template v-if="modelValue">
          <span class="h-4 border-l border-line" aria-hidden="true" />
          <span class="max-w-40 truncate text-primary-700 dark:text-primary-300" data-testid="account-type-filter-value">{{ picked }}</span>
        </template>
      </button>
    </template>
    <template #header>
      <div class="-mx-4 -mb-2 -mt-1.5 text-sm text-fg" data-testid="account-type-menu">
        <div class="relative p-2">
          <SIcon name="search" class="pointer-events-none absolute left-4 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
          <input
            ref="search"
            v-model="query"
            type="search"
            class="input h-8 rounded-full pl-8"
            :placeholder="t('accounts.typeFilter.search')"
            :aria-label="t('accounts.typeFilter.search')"
            data-testid="account-type-search"
            @keydown.home.stop
            @keydown.end.stop
            @keydown.enter.prevent="pickFirst"
          >
        </div>
        <div class="max-h-72 overflow-y-auto px-1 pb-1" role="group">
          <button
            v-if="!query.trim()"
            type="button"
            role="menuitemradio"
            :aria-checked="!modelValue"
            tabindex="-1"
            class="dropdown-item gap-2.5 rounded-md px-3"
            data-testid="account-type-option"
            data-value=""
            @click="pick('')"
          >
            <span class="flex h-4 w-4 shrink-0 items-center justify-center rounded-full border" :class="!modelValue ? 'border-primary-600 bg-primary-600 text-white' : 'border-line'"><SIcon v-if="!modelValue" name="check" class="h-3 w-3" /></span>
            <span class="min-w-0 flex-1 truncate font-medium">{{ t('accounts.typeFilter.all') }}</span>
            <span class="font-mono text-xs text-fg-muted" data-testid="account-type-count">{{ countText(total) }}</span>
          </button>
          <button
            v-for="c in shown"
            :key="c.value"
            type="button"
            role="menuitemradio"
            :aria-checked="modelValue === c.value"
            tabindex="-1"
            class="dropdown-item gap-2.5 rounded-md px-3"
            :class="c.plugin ? '!pl-9' : ''"
            data-testid="account-type-option"
            :data-value="c.value"
            @click="pick(c.value)"
          >
            <span class="flex h-4 w-4 shrink-0 items-center justify-center rounded-full border" :class="modelValue === c.value ? 'border-primary-600 bg-primary-600 text-white' : 'border-line'"><SIcon v-if="modelValue === c.value" name="check" class="h-3 w-3" /></span>
            <PluginAvatar v-if="c.avatar" :name="c.avatar.name" :plugin-key="c.avatar.pluginKey" :icon="c.avatar.icon" :asset-base="c.avatar.assetBase" size="xs" />
            <span class="min-w-0 flex-1 truncate" :class="c.plugin ? 'text-fg-muted' : ''">{{ c.label }}</span>
            <span class="font-mono text-xs text-fg-muted" data-testid="account-type-count">{{ countText(count(c.value)) }}</span>
          </button>
          <p v-if="!shown.length && query.trim()" class="px-3 py-2 text-xs text-fg-muted">{{ t('accounts.typeFilter.none') }}</p>
        </div>
        <div class="border-t border-line p-1">
          <button type="button" role="menuitem" tabindex="-1" class="dropdown-item" :disabled="!modelValue" data-testid="account-type-clear" @click="pick('')">{{ t('accounts.typeFilter.clear') }}</button>
        </div>
      </div>
    </template>
  </SDropdown>
</template>
