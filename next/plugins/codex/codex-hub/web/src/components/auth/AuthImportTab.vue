<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { UploadFilled } from '@element-plus/icons-vue'
import { importAccountTokens } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { parseAuthJsonInput } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const rawJson = ref('')
const importing = ref(false)
const tokens = reactive({
  access_token: '',
  refresh_token: '',
  id_token: ''
})

function handleJsonPaste() {
  const parsed = parseAuthJsonInput(rawJson.value)
  if (parsed) {
    if (parsed.access_token) tokens.access_token = parsed.access_token
    if (parsed.refresh_token) tokens.refresh_token = parsed.refresh_token
    if (parsed.id_token) tokens.id_token = parsed.id_token
    ElMessage.success('已从 JSON 自动提取 Token 字段')
  }
}

async function handleImport() {
  if (rawJson.value.trim() && !tokens.access_token.trim()) {
    handleJsonPaste()
  }
  const at = tokens.access_token.trim()
  if (!at) {
    ElMessage.warning('请填写 access_token 或粘贴完整的 auth.json JSON 对象')
    return
  }

  importing.value = true
  try {
    const res = await importAccountTokens({
      ...props.commonFields,
      access_token: at,
      refresh_token: tokens.refresh_token.trim() || undefined,
      id_token: tokens.id_token.trim() || undefined
    })
    ElMessage.success('凭证导入成功')
    emit('completed', res)
  } catch {
    // Handled by apiRequest
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div class="cxh-auth-tab">
    <div class="cxh-step-intro">
      支持直接粘贴本地 <code>~/.codex/auth.json</code>（或存量 JSON 凭证）一键识别，也可分别填入令牌换发 <code>cxh_ak_...</code> 单号密钥。
    </div>

    <div class="cxh-json-box">
      <div class="cxh-field-lbl">快捷解析 auth.json / JSON 对象（可选）</div>
      <el-input
        v-model="rawJson"
        type="textarea"
        :rows="3"
        class="cxh-mono"
        placeholder='粘贴 {"tokens":{"access_token":"...","refresh_token":"...","id_token":"..."}} 自动提取'
        @input="handleJsonPaste"
      />
    </div>

    <div class="cxh-token-fields">
      <div>
        <div class="cxh-field-lbl">Access Token <span class="cxh-req">*</span></div>
        <el-input
          v-model="tokens.access_token"
          placeholder="eyJhbGciOiJSUzI1NiIs..."
          class="cxh-mono"
          clearable
        />
      </div>
      <div>
        <div class="cxh-field-lbl">Refresh Token（强烈建议提供以支持自动单飞续期）</div>
        <el-input
          v-model="tokens.refresh_token"
          placeholder="rt_..."
          class="cxh-mono"
          clearable
        />
      </div>
      <div>
        <div class="cxh-field-lbl">ID Token（用于解析邮箱、ChatGPT 套餐与账单到期时间）</div>
        <el-input
          v-model="tokens.id_token"
          placeholder="eyJhbGciOiJSUzI1NiIs..."
          class="cxh-mono"
          clearable
        />
      </div>
    </div>

    <div class="cxh-submit-bar">
      <el-button type="primary" :icon="UploadFilled" :loading="importing" @click="handleImport">
        导入凭证并签发单号 Key
      </el-button>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: #475569; line-height: 1.55; margin-bottom: 12px; }
.cxh-json-box { margin-bottom: 12px; }
.cxh-field-lbl { font-size: 12px; font-weight: 600; color: #334155; margin-bottom: 5px; }
.cxh-req { color: #dc2626; }
.cxh-token-fields { display: flex; flex-direction: column; gap: 10px; }
.cxh-submit-bar { margin-top: 14px; display: flex; justify-content: flex-end; }
</style>
