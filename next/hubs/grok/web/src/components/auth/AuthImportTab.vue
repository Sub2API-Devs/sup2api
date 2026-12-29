<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { UploadFilled } from '@element-plus/icons-vue'
import { importAccountTokens } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { t } from '@/kit'
import { parseCredentialsJson, type ImportedProfile, type ImportedTokens } from '@/utils/credentials'

const props = defineProps<{
  commonFields: AuthCommonFields
  disabled?: boolean
}>()
const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
  /** The pasted JSON also held an agent id, base URL or client identity. */
  (e: 'profile', profile: ImportedProfile): void
}>()

const TOKEN_FIELDS = [
  { key: 'access_token', labelKey: 'authDialog.accessTokenLabel' },
  { key: 'refresh_token', labelKey: 'authDialog.refreshTokenLabel' },
  { key: 'id_token', labelKey: 'authDialog.idTokenLabel' }
] as const

const json = ref('')
const importing = ref(false)
const tokens = reactive<ImportedTokens>({ access_token: '', refresh_token: '', id_token: '', expires_at: undefined })

function handleJson(text: string) {
  json.value = text
  const parsed = parseCredentialsJson(text)
  if (!parsed) return
  // The whole set is replaced, so tokens of two accounts never mix.
  Object.assign(tokens, parsed.tokens)
  emit('profile', parsed.profile)
  ElMessage.success(t('authDialog.importFilledToast'))
}

function editToken(key: (typeof TOKEN_FIELDS)[number]['key'], value: string) {
  tokens[key] = value
  // The expiry read from the JSON belongs to its access token only.
  if (key === 'access_token') tokens.expires_at = undefined
}

async function handleImport() {
  const accessToken = tokens.access_token.trim()
  if (!accessToken) {
    ElMessage.warning(t('authDialog.importRequired'))
    return
  }
  importing.value = true
  try {
    const res = await importAccountTokens({
      ...props.commonFields,
      access_token: accessToken,
      refresh_token: tokens.refresh_token.trim() || undefined,
      id_token: tokens.id_token.trim() || undefined,
      expires_at: tokens.expires_at
    })
    ElMessage.success(t('authDialog.importedToast'))
    emit('completed', res)
  } catch {
    // Shown by apiRequest
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div>
    <p class="cxh-tab-intro">{{ t('authDialog.importIntro') }}</p>
    <label>
      <span class="cxh-field-label">{{ t('authDialog.importJsonLabel') }}</span>
      <el-input
        :model-value="json"
        type="textarea"
        :rows="3"
        class="cxh-mono"
        :placeholder="t('authDialog.importJsonPlaceholder')"
        data-testid="import-json"
        @update:model-value="handleJson"
      />
    </label>
    <label v-for="field in TOKEN_FIELDS" :key="field.key" class="cxh-token-field">
      <span class="cxh-field-label">{{ t(field.labelKey) }}</span>
      <el-input
        :model-value="tokens[field.key]"
        class="cxh-mono"
        autocomplete="off"
        :data-testid="`import-${field.key}`"
        clearable
        @update:model-value="(v: string) => editToken(field.key, v)"
      />
    </label>
    <div class="cxh-submit-row">
      <el-button type="primary" :icon="UploadFilled" :loading="importing" :disabled="disabled" data-testid="import-submit" @click="handleImport">
        {{ t('authDialog.importBtn') }}
      </el-button>
    </div>
  </div>
</template>

<style scoped src="./auth-tab.css"></style>
<style scoped>
.cxh-token-field { display: block; margin-top: 10px; }
</style>
