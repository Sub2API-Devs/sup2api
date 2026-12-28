<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { Lock, User } from '@element-plus/icons-vue'
import { setAuthSession } from '@/api/client'
import { adminLogin } from '@/api/hub'

const router = useRouter()
const formRef = ref<FormInstance>()
const submitting = ref(false)

const form = reactive({
  username: '',
  password: ''
})

const rules: FormRules<typeof form> = {
  username: [{ required: true, message: '请输入管理员账号', trigger: 'blur' }],
  password: [{ required: true, message: '请输入登录密码', trigger: 'blur' }]
}

async function handleLogin() {
  if (!formRef.value) return
  const valid = await formRef.value.validate().catch(() => false)
  if (!valid) return

  submitting.value = true
  try {
    const res = await adminLogin(form.username.trim(), form.password)
    if (!res?.token) {
      ElMessage.error('服务端未返回有效登录令牌')
      return
    }
    setAuthSession(
      res.token,
      res.user ?? { id: 0, username: form.username.trim(), role: 'admin' }
    )
    ElMessage.success('登录成功')
    await router.replace('/accounts')
  } catch {
    // Error toast already handled by apiRequest
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="cxh-login-page">
    <div class="cxh-login-card">
      <div class="cxh-login-brand">
        <div class="cxh-login-logo">CH</div>
        <div>
          <h1 class="cxh-login-title">Codex Hub · 单客户端反代中心</h1>
          <p class="cxh-login-sub">单实例客户端仿真 · 独立住宅代理 · 双层密钥隔离</p>
        </div>
      </div>

      <el-form
        ref="formRef"
        :model="form"
        :rules="rules"
        label-position="top"
        size="large"
        @submit.prevent="handleLogin"
      >
        <el-form-item label="管理员用户名" prop="username">
          <el-input
            v-model="form.username"
            placeholder="请输入管理员用户名"
            :prefix-icon="User"
            autocomplete="username"
          />
        </el-form-item>

        <el-form-item label="管理员密码" prop="password">
          <el-input
            v-model="form.password"
            type="password"
            show-password
            placeholder="请输入登录密码"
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
          登录管理控制台
        </el-button>
      </el-form>
    </div>
  </div>
</template>

<style scoped>
.cxh-login-page {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: radial-gradient(circle at 20% 20%, #1e293b 0%, #0f172a 75%);
}

.cxh-login-card {
  width: 100%;
  max-width: 430px;
  background: #ffffff;
  border-radius: 14px;
  padding: 34px 32px 30px;
  box-shadow: 0 24px 60px rgba(0, 0, 0, 0.36);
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
  background: linear-gradient(135deg, #2563eb, #38bdf8);
  color: #ffffff;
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
  color: #0f172a;
}

.cxh-login-sub {
  margin: 4px 0 0;
  font-size: 12px;
  color: #64748b;
}

.cxh-login-btn {
  width: 100%;
  margin-top: 8px;
  font-weight: 600;
}
</style>
