<script setup lang="ts">
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { Lock, User } from '@element-plus/icons-vue'
import PreferenceToggles from '../components/PreferenceToggles.vue'
import { useHubKit } from '../kit'

const props = withDefaults(defineProps<{ /** Where to go after signing in. */ homePath?: string }>(), { homePath: '/' })

const { brand, client, adminApi, preferences } = useHubKit()
const { locale, t } = preferences
const router = useRouter()
const formRef = ref<FormInstance>()
const submitting = ref(false)

const form = reactive({
  username: '',
  password: ''
})

const rules = computed<FormRules<typeof form>>(() => ({
  username: [{ required: true, message: t('login.usernameRequired'), trigger: 'blur' }],
  password: [{ required: true, message: t('login.passwordRequired'), trigger: 'blur' }]
}))

// Re-run only the fields already showing an error so their messages follow the new language.
watch(locale, async () => {
  await nextTick()
  const failing = formRef.value?.fields.filter((field) => field.validateState === 'error') ?? []
  await Promise.allSettled(failing.map((field) => field.validate('')))
})

async function handleLogin() {
  if (!formRef.value) return
  const valid = await formRef.value.validate().catch(() => false)
  if (!valid) return

  submitting.value = true
  try {
    const res = await adminApi.adminLogin(form.username.trim(), form.password)
    if (!res?.token) {
      ElMessage.error(t('login.invalidTokenToast'))
      return
    }
    client.setAuthSession(
      res.token,
      res.user ?? { id: 0, username: form.username.trim(), role: 'admin' }
    )
    ElMessage.success(t('login.successToast'))
    await router.replace(props.homePath)
  } catch {
    // Error toast already handled by apiRequest
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="cxh-login-page">
    <PreferenceToggles class="cxh-login-prefs" />
    <div class="cxh-login-card">
      <div class="cxh-login-brand">
        <div class="cxh-login-logo">{{ brand.logoText }}</div>
        <div>
          <h1 class="cxh-login-title">{{ t('app.serviceBadge') }}</h1>
          <p class="cxh-login-sub">{{ t('login.subtitle') }}</p>
        </div>
      </div>

      <el-form
        ref="formRef"
        :model="form"
        :rules="rules"
        :validate-on-rule-change="false"
        label-position="top"
        size="large"
        @submit.prevent="handleLogin"
      >
        <el-form-item :label="t('login.usernameLabel')" prop="username">
          <el-input
            v-model="form.username"
            :placeholder="t('login.usernamePlaceholder')"
            :prefix-icon="User"
            autocomplete="username"
          />
        </el-form-item>

        <el-form-item :label="t('login.passwordLabel')" prop="password">
          <el-input
            v-model="form.password"
            type="password"
            show-password
            :placeholder="t('login.passwordPlaceholder')"
            :prefix-icon="Lock"
            autocomplete="current-password"
            @keyup.enter="handleLogin"
          />
        </el-form-item>

        <el-button
          type="primary"
          size="large"
          class="cxh-login-btn"
          :loading="submitting"
          @click="handleLogin"
        >
          {{ t('login.submitButton') }}
        </el-button>
      </el-form>
    </div>
  </div>
</template>

<style scoped>
.cxh-login-page {
  position: relative;
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: var(--cxh-login-bg);
}

.cxh-login-prefs {
  position: absolute;
  top: 20px;
  right: 24px;
}

.cxh-login-card {
  width: 100%;
  max-width: 430px;
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-border);
  border-radius: 14px;
  padding: 34px 32px 30px;
  box-shadow: var(--cxh-login-shadow);
}

.cxh-login-brand {
  display: flex;
  align-items: center;
  gap: 14px;
  margin-bottom: 26px;
}

.cxh-login-logo {
  width: 44px;
  height: 44px;
  border-radius: 11px;
  background: linear-gradient(135deg, var(--cxh-accent), var(--cxh-accent-glow));
  color: var(--cxh-on-accent);
  font-weight: 700;
  font-size: 16px;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.cxh-login-title {
  margin: 0;
  font-size: 18px;
  font-weight: 700;
  color: var(--cxh-text);
}

.cxh-login-sub {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--cxh-muted);
}

.cxh-login-btn {
  width: 100%;
  margin-top: 8px;
  font-weight: 600;
}
</style>
