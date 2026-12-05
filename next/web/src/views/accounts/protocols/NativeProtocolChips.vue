<script setup lang="ts">
// 原生协议 of the protocol card (prototype): the protocols the account type
// speaks, passed through as they are and all open by default; unticking
// one closes it.
import { useI18n } from 'vue-i18n'
import { SCheckbox } from '@sub2api/ui'
import { useProtocolLabels } from './protocolLabels'
import type { ProtocolEditor } from './useProtocolEdit'
import type { ProtocolScope } from './useProtocolScope'

defineProps<{ editor: ProtocolEditor; scope: ProtocolScope; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
</script>

<template>
  <section class="space-y-2" data-testid="native-protocols">
    <header class="flex flex-wrap items-baseline justify-between gap-x-3">
      <h4 class="text-sm font-semibold text-fg">{{ t('accounts.protocols.scope.bind') }}</h4>
      <span class="text-xs text-fg-subtle">{{ t('accounts.protocols.scope.bindHint') }}</span>
    </header>
    <div class="flex flex-wrap gap-x-5 gap-y-2">
      <SCheckbox
        v-for="c in editor.columns.value.own"
        :key="c.key"
        :model-value="scope.scopeOf(c) !== 'off'"
        :disabled="disabled"
        :label="labels.columnName(c)"
        :title="`${c.method} ${c.path}`"
        :data-protocol="c.key"
        @update:model-value="scope.setScope(c, $event ? 'all' : 'off')"
      />
    </div>
  </section>
</template>
