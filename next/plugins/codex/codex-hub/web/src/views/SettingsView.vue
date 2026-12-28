<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import { DEFAULT_HUB_SETTINGS, fetchHubSettings, saveHubSettings } from '@/api/hub'
import { useCurrentUser } from '@/api/client'
import type { HubSettings } from '@/api/types'
import ClientIdentityFields from '@/components/ClientIdentityFields.vue'

const { isViewer } = useCurrentUser()
const loading = ref(false)
const saving = ref(false)
const form = ref<HubSettings>({ ...DEFAULT_HUB_SETTINGS })

const autoResetRuleSummary = computed(() => {
  const days = form.value.auto_reset_days
  if (form.value.auto_reset_threshold_dir === 'lte') {
    return `仅当 7d 周用量达到 100% 且距自然周刷新进入最后 ${days} 天内（≤ ${days} 天）时，自动核销 1 张最早过期的官方重置卡。`
  }
  return `仅当 7d 周用量达到 100% 且距自然周刷新还剩不少于 ${days} 天（≥ ${days} 天）时，自动核销 1 张最早过期的官方重置卡。`
})

async function loadSettings() {
  loading.value = true
  try {
    form.value = await fetchHubSettings()
  } catch {
    // Handled by apiRequest
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void loadSettings()
})

function handleRestoreDefaults() {
  form.value = {
    ...form.value,
    ...DEFAULT_HUB_SETTINGS
  }
  ElMessage.info('已填入官方 0.180.0 推荐默认配置，点击「保存全局设置」生效')
}

async function handleSave() {
  saving.value = true
  try {
    form.value = await saveHubSettings(form.value)
    ElMessage.success('全局客户端与遥测设置已保存')
  } catch {
    // Handled by apiRequest
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div v-loading="loading">
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">全局客户端与遥测设置</h2>
        <p class="cxh-page-subtitle">
          配置 Codex Hub 单实例客户端仿真引擎（sub2api-codex-cli 0.180.0）的全局默认身份、遥测驻留与额度自动化规则
        </p>
      </div>
      <div class="cxh-header-btns">
        <el-button :icon="RefreshLeft" :disabled="isViewer" @click="handleRestoreDefaults">恢复推荐默认</el-button>
        <el-button type="primary" :icon="Check" :loading="saving" :disabled="isViewer" @click="handleSave">
          保存全局设置
        </el-button>
      </div>
    </div>

    <el-form :disabled="isViewer" class="cxh-settings-stack">
      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">1. 默认客户端身份（Codex 0.180.0 官方预设）</div>
        </template>
        <div class="cxh-sec-desc">
          未单独覆盖身份的账号在发起 OAuth / 设备码授权、Responses 请求、测活、Token 刷新与用量查询时统一使用此身份。
        </div>
        <ClientIdentityFields
          v-model:originator="form.originator"
          v-model:user-agent="form.user_agent"
          :allow-inherit="false"
        />
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">2. 传输桥、客户端遥测与密文整流</div>
        </template>

        <div class="cxh-switch-list">
          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">客户端后台遥测驻留 (telemetry_enabled)</div>
              <div class="cxh-switch-desc">
                开启后按官方 0.180.0 行为维护每账号独立进程驻留窗口，发送 Statsig、models、config/bundle、OTLP 指标及 84 字段 codex_turn_event。
              </div>
            </div>
            <el-switch v-model="form.telemetry_enabled" />
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">原生 Responses WebSocket (native_websocket_enabled)</div>
              <div class="cxh-switch-desc">
                开启后由随包 sub2api-codex-cli (rustls + aws-lc-rs) 直接桥接上游 WebSocket /v1/responses，严格对齐官方握手与帧序列。
              </div>
            </div>
            <el-switch v-model="form.native_websocket_enabled" />
          </div>

          <div v-if="form.native_websocket_enabled" class="cxh-sub-field">
            <span class="cxh-sub-label">每账号上游 WebSocket 最大并发连接数 (ws_max_connections)</span>
            <el-input-number v-model="form.ws_max_connections" :min="1" :max="1024" :step="1" />
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">HTTP 400 加密内容整流 (encrypted_rectify_enabled)</div>
              <div class="cxh-switch-desc">
                跨账号切换会话导致上游无法解密历史 encrypted_content 返回 400 时，自动剥离无法解密的密文块并用同一账号无感重发。
              </div>
            </div>
            <el-switch v-model="form.encrypted_rectify_enabled" />
          </div>
        </div>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">3. 额度耗尽自动化（官方重置卡 & 积分策略）</div>
        </template>

        <div class="cxh-switch-list">
          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">自动使用官方重置卡 (auto_reset_enabled)</div>
              <div class="cxh-switch-desc">
                默认关闭。开启后当 7d 周配额满 100% 且满足下方剩余时间条件时自动核销 1 张重置卡并轮换会话槽（5h 满但 7d 未满不消耗）。单账号可独立覆盖。
              </div>
            </div>
            <el-switch v-model="form.auto_reset_enabled" />
          </div>

          <div class="cxh-threshold-box">
            <div class="cxh-threshold-controls">
              <span class="cxh-sub-label">7d 周线剩余时间触发阈值：</span>
              <el-select v-model="form.auto_reset_threshold_dir" style="width: 130px">
                <el-option label="剩余 ≥ (gte)" value="gte" />
                <el-option label="剩余 ≤ (lte)" value="lte" />
              </el-select>
              <el-input-number
                v-model="form.auto_reset_days"
                :min="0"
                :max="7"
                :step="0.5"
                :precision="1"
              />
              <span class="cxh-muted-text">天（范围 0 ~ 7 天）</span>
            </div>
            <div class="cxh-rule-preview">{{ autoResetRuleSummary }}</div>
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">自动使用积分 Credits (auto_credits_enabled)</div>
              <div class="cxh-switch-desc">
                默认关闭（满 100% 时由 sup2api 预检护盾跳过派单以保护积分余额）；开启后允许额度满时继续消耗账号 Credits 余额。
              </div>
            </div>
            <el-switch v-model="form.auto_credits_enabled" />
          </div>
        </div>
      </el-card>
    </el-form>
  </div>
</template>

<style scoped>
.cxh-header-btns { display: flex; gap: 10px; }
.cxh-settings-stack { display: flex; flex-direction: column; gap: 16px; max-width: 960px; }
.cxh-sec-title { font-size: 15px; font-weight: 600; color: #0f172a; }
.cxh-sec-desc { font-size: 12.5px; color: #64748b; margin-bottom: 12px; line-height: 1.5; }
.cxh-switch-list { display: flex; flex-direction: column; gap: 16px; }
.cxh-switch-item {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 20px;
  padding-bottom: 14px;
  border-bottom: 1px solid #f1f5f9;
}
.cxh-switch-item:last-child { border-bottom: none; padding-bottom: 0; }
.cxh-switch-title { font-size: 14px; font-weight: 600; color: #1e293b; }
.cxh-switch-desc { margin-top: 4px; font-size: 12.5px; color: #64748b; line-height: 1.55; }
.cxh-sub-field {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 10px 14px;
  background: #f8fafc;
  border: 1px solid #e2e8f0;
  border-radius: 8px;
}
.cxh-sub-label { font-size: 13px; font-weight: 500; color: #334155; }
.cxh-threshold-box {
  padding: 12px 14px;
  background: #f8fafc;
  border: 1px solid #e2e8f0;
  border-radius: 8px;
}
.cxh-threshold-controls { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.cxh-rule-preview { margin-top: 8px; font-size: 12px; color: #2563eb; }
</style>
