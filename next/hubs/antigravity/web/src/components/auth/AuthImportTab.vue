<script setup lang="ts">
import { computed, ref } from 'vue'
import { importAccount } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{ commonFields: AuthCommonFields }>()
const emit = defineEmits<{ (e: 'completed', result: AuthCompleteResult): void }>()

const raw = ref('')
const importing = ref(false)

// The Hub finds the token in the text; only a cut-off JSON is worth catching here.
const brokenJson = computed(() => {
  const text = raw.value.trim()
  if (!/^[{[]/.test(text)) return false
  try {
    JSON.parse(text)
    return false
  } catch {
    return true
  }
})

async function handleImport() {
  importing.value = true
  try {
    emit('completed', await importAccount({ ...props.commonFields, raw_input: raw.value.trim() }))
  } catch {
    // Handled by apiRequest
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div>
    <p class="agh-intro">{{ t('auth.importIntro') }}</p>
    <el-input
      v-model="raw"
      type="textarea"
      :rows="6"
      class="cxh-mono"
      autocomplete="off"
      :aria-label="t('auth.importLabel')"
      :placeholder="t('auth.importPlaceholder')"
      data-testid="input-import"
    />
    <div v-if="brokenJson" class="agh-warn" data-testid="import-warning">{{ t('auth.importBadJson') }}</div>
    <div class="agh-submit">
      <el-button
        type="primary"
        :loading="importing"
        :disabled="!raw.trim() || brokenJson"
        data-testid="btn-import"
        @click="handleImport"
      >
        {{ t('auth.importSubmit') }}
      </el-button>
    </div>
  </div>
</template>

<style scoped>
.agh-intro { margin: 0 0 12px; font-size: 12.5px; line-height: 1.55; color: var(--cxh-text-secondary); }
.agh-warn { margin-top: 6px; font-size: 12px; color: var(--cxh-danger-text); }
.agh-submit { margin-top: 12px; display: flex; justify-content: flex-end; }
</style>
