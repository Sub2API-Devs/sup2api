<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import {
  Key,
  Monitor,
  Moon,
  Refresh,
  Setting,
  Sunny,
  SwitchButton,
  UserFilled
} from '@element-plus/icons-vue'
import { clearAuthSession, getAuthToken, setAuthSession, useCurrentUser } from '@/api/client'
import { adminLogout, fetchAdminMe } from '@/api/hub'
import type { AdminUser } from '@/api/types'
import { useAutoRefreshState, type RefreshIntervalSec } from '@/composables/useAutoRefresh'
import { usePreferences, type MessageKey } from '@/composables/usePreferences'

const route = useRoute()
const router = useRouter()
const { refreshIntervalSec, triggerManualRefresh } = useAutoRefreshState()
const { currentUser: sessionUser } = useCurrentUser()
const { isDark, t, toggleLocale, toggleTheme } = usePreferences()

const currentUser = computed<AdminUser>(
  () => sessionUser.value ?? { id: 0, username: 'admin', role: 'admin' }
)
const loggingOut = ref(false)

const activePath = computed(() => route.path)
const currentPageTitle = computed(() => {
  const titleKey = route.meta.titleKey
  return typeof titleKey === 'string' ? t(titleKey as MessageKey) : t('app.consoleFallback')
})

const refreshOptions = computed<{ label: string; value: RefreshIntervalSec }[]>(() => [
  { label: t('app.autoRefreshOff'), value: 0 },
  { label: t('app.autoRefresh10s'), value: 10 },
  { label: t('app.autoRefresh30s'), value: 30 }
])

onMounted(async () => {
  try {
    const me = await fetchAdminMe()
    setAuthSession(getAuthToken(), me)
  } catch {
    // Fallback to cached user info
  }
})

async function handleLogout() {
  loggingOut.value = true
  try {
    await adminLogout()
  } catch {
    // Clear local session regardless of server status
  } finally {
    clearAuthSession()
    loggingOut.value = false
    ElMessage.success(t('app.loggedOutToast'))
    await router.replace('/login')
  }
}
</script>

<template>
  <el-container class="cxh-shell">
    <el-aside width="248px" class="cxh-sidebar">
      <div class="cxh-brand">
        <div class="cxh-brand-logo">CH</div>
        <div class="cxh-brand-meta">
          <div class="cxh-brand-name">{{ t('app.brandName') }}</div>
          <div class="cxh-brand-sub">{{ t('app.brandSub') }}</div>
        </div>
      </div>

      <el-menu
        :default-active="activePath"
        router
        class="cxh-menu"
        background-color="transparent"
        text-color="#cbd5e1"
        active-text-color="#ffffff"
      >
        <el-menu-item index="/accounts">
          <el-icon><Monitor /></el-icon>
          <span>{{ t('nav.accounts') }}</span>
        </el-menu-item>
        <el-menu-item index="/api-keys">
          <el-icon><Key /></el-icon>
          <span>{{ t('nav.apiKeys') }}</span>
        </el-menu-item>
        <el-menu-item index="/settings">
          <el-icon><Setting /></el-icon>
          <span>{{ t('nav.settings') }}</span>
        </el-menu-item>
      </el-menu>

      <div class="cxh-sidebar-footer">
        <div class="cxh-arch-note">
          {{ t('app.footerNote') }}
        </div>
      </div>
    </el-aside>

    <el-container class="cxh-main-wrap">
      <el-header height="60px" class="cxh-topbar">
        <div class="cxh-topbar-left">
          <span class="cxh-service-badge">{{ t('app.serviceBadge') }}</span>
          <span class="cxh-divider">/</span>
          <span class="cxh-current-route">{{ currentPageTitle }}</span>
        </div>

        <div class="cxh-topbar-right">
          <div class="cxh-refresh-group">
            <el-select v-model="refreshIntervalSec" size="small" style="width: 148px">
              <el-option
                v-for="opt in refreshOptions"
                :key="opt.value"
                :label="opt.label"
                :value="opt.value"
              />
            </el-select>
            <el-tooltip :content="t('app.refreshNowTip')" placement="bottom">
              <el-button size="small" :icon="Refresh" @click="triggerManualRefresh" />
            </el-tooltip>
          </div>

          <div class="cxh-pref-group">
            <el-tooltip :content="isDark ? t('app.themeToLight') : t('app.themeToDark')" placement="bottom">
              <el-button
                size="small"
                :icon="isDark ? Sunny : Moon"
                :aria-label="isDark ? t('app.themeToLight') : t('app.themeToDark')"
                data-testid="btn-toggle-theme"
                @click="toggleTheme"
              />
            </el-tooltip>
            <el-tooltip :content="t('app.langToggleTip')" placement="bottom">
              <el-button
                size="small"
                class="cxh-lang-btn"
                :aria-label="t('app.langToggleTip')"
                data-testid="btn-toggle-locale"
                @click="toggleLocale"
              >
                {{ t('app.langToggleLabel') }}
              </el-button>
            </el-tooltip>
          </div>

          <div class="cxh-user-pill">
            <el-icon><UserFilled /></el-icon>
            <span>{{ currentUser.username }}</span>
            <el-tag v-if="currentUser.role" size="small" type="info" effect="plain">
              {{ currentUser.role }}
            </el-tag>
          </div>

          <el-button
            size="small"
            type="danger"
            plain
            :icon="SwitchButton"
            :loading="loggingOut"
            @click="handleLogout"
          >
            {{ t('app.logout') }}
          </el-button>
        </div>
      </el-header>

      <el-main class="cxh-content">
        <router-view />
      </el-main>
    </el-container>
  </el-container>
</template>

<style scoped>
.cxh-shell {
  min-height: 100vh;
}

.cxh-sidebar {
  background: var(--cxh-sidebar-bg);
  color: rgba(248, 250, 252, 0.96);
  display: flex;
  flex-direction: column;
  border-right: 1px solid var(--cxh-sidebar-border);
}

.cxh-brand {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 18px 18px 16px;
  border-bottom: 1px solid rgba(148, 163, 184, 0.14);
}

.cxh-brand-logo {
  width: 36px;
  height: 36px;
  border-radius: 9px;
  background: linear-gradient(135deg, var(--cxh-accent), #38bdf8);
  color: #fff;
  font-weight: 700;
  font-size: 14px;
  display: flex;
  align-items: center;
  justify-content: center;
  letter-spacing: 0.5px;
  flex-shrink: 0;
}

.cxh-brand-name {
  font-size: 15px;
  font-weight: 600;
  color: #fff;
  line-height: 1.25;
}

.cxh-brand-sub {
  font-size: 11px;
  color: rgba(148, 163, 184, 0.9);
  margin-top: 2px;
}

.cxh-menu {
  border-right: none;
  padding: 10px 8px;
  flex: 1;
}

.cxh-menu :deep(.el-menu-item) {
  height: 44px;
  line-height: 44px;
  border-radius: 8px;
  margin-bottom: 4px;
  font-size: 13.5px;
}

.cxh-menu :deep(.el-menu-item:hover) {
  background-color: var(--cxh-sidebar-hover) !important;
}

.cxh-menu :deep(.el-menu-item.is-active) {
  background-color: var(--cxh-accent) !important;
  font-weight: 600;
}

.cxh-sidebar-footer {
  padding: 14px 16px;
  border-top: 1px solid rgba(148, 163, 184, 0.12);
}

.cxh-arch-note {
  font-size: 11.5px;
  color: rgba(148, 163, 184, 0.78);
  text-align: center;
}

.cxh-main-wrap {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.cxh-topbar {
  background: var(--cxh-surface);
  border-bottom: 1px solid var(--cxh-border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 24px;
  gap: 16px;
}

.cxh-topbar-left {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.cxh-service-badge {
  font-size: 13px;
  font-weight: 600;
  color: var(--cxh-text-secondary);
}

.cxh-divider {
  color: var(--cxh-subtle);
}

.cxh-current-route {
  font-size: 14px;
  font-weight: 600;
  color: var(--cxh-text);
}

.cxh-topbar-right {
  display: flex;
  align-items: center;
  gap: 12px;
}

.cxh-refresh-group,
.cxh-pref-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

.cxh-lang-btn {
  font-weight: 600;
  min-width: 42px;
}

.cxh-user-pill {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--cxh-text-secondary);
  padding: 4px 10px;
  border-radius: 6px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
}

.cxh-content {
  padding: 22px 24px 32px;
  overflow-x: auto;
}
</style>
