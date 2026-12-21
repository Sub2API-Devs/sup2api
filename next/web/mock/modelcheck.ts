import { readFileSync, existsSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join, normalize } from 'node:path'
import { accounts } from './accounts'
import { groups } from './groups'
import { uiPluginVersion } from './pluginManifest'
import { fail, on } from './router'

// Mock of the modelcheck plugin routes (/p/modelcheck/*, CONTRACTS §164) and
// its native UI from plugins/modelcheck/ui/native/dist (build it first). The
// configuration and the latest results are kept in memory; a run marks its
// targets as checking and settles them about 4 s later. The account list
// shows the decorations: chatgpt-codex (#30) matches 3/3, chatgpt-plus (#29)
// has a mismatch (2/4), openai-main (#19) is pending; claude-bak (#13) is
// exempt and shows nothing; claude-key-1 (#21) has a failed check.

const MC_DIST = fileURLToPath(new URL('../../plugins/modelcheck/ui/native/dist/', import.meta.url))

export const modelcheckUIPlugin = {
  key: 'modelcheck',
  ...uiPluginVersion('modelcheck'),
  name: { en: 'Model Verification', zh: '模型检测' },
  menus: [{ id: 'modelcheck', section: 'gateway', label: { en: 'Model Verification', zh: '模型检测' }, page: 'dashboard', icon: 'check' }],
  pages: { dashboard: { type: 'native', title: { en: 'Model Verification', zh: '模型检测' }, component: 'ModelCheckDashboard' } },
  account_actions: [{ id: 'verify', label: { en: 'Verify models now', zh: '立即检测模型' }, icon: 'play', permission: 'modelcheck:manage', component: 'ModelCheckModal', route: 'POST /run', bulk: true }],
  slots: [
    { slot: 'account.list.toolbar', component: 'ModelCheckMismatchChip', permission: 'modelcheck:read' },
    { slot: 'account.list.quota', component: 'ModelCheckAccountBadge', permission: 'modelcheck:read' },
    { slot: 'account.detail.tabs', component: 'ModelCheckAccountTab', permission: 'modelcheck:read' }
  ],
  native_entry: 'ui/native/entry.js',
  trust: 'official'
}

export function modelcheckAsset(path: string): { type: string; body: Buffer } | null {
  if (!path.startsWith('ui/native/')) return null
  const rel = normalize(path.slice('ui/native/'.length))
  if (rel.startsWith('..')) return null
  const file = join(MC_DIST, rel)
  if (!existsSync(file)) return null
  return { type: rel.endsWith('.css') ? 'text/css' : 'text/javascript', body: readFileSync(file) }
}

// ---- catalog: the native chat protocols and inspectable models per account plugin

const CODEX_MODELS = ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-astra', 'gpt-6-luna']
const NATIVE: Record<string, { protocols: string[]; models: string[] }> = {
  codex: { protocols: ['openai.responses'], models: CODEX_MODELS },
  openai: { protocols: ['openai.responses', 'openai.chat'], models: ['gpt-4o', 'gpt-4o-mini'] },
  anthropic: { protocols: ['anthropic.messages'], models: ['claude-sonnet-4-5', 'claude-opus-4-1', 'claude-haiku-4-5'] },
  relay: { protocols: ['anthropic.messages'], models: ['claude-sonnet-4-5', 'claude-opus-4-1'] },
  gemini: { protocols: ['gemini.generate'], models: ['gemini-2.5-pro', 'gemini-2.5-flash'] }
}

function catalogAccounts() {
  return accounts
    .filter((a) => !a.orphaned)
    .map((a) => {
      const n = NATIVE[a.plugin_key] ?? { protocols: [], models: [] }
      const models = a.models?.length ? n.models.filter((m) => a.models.includes(m)) : n.models
      return {
        id: a.id,
        name: a.name,
        plugin_key: a.plugin_key,
        type: a.type,
        status: a.status,
        group_ids: a.group_ids ?? [],
        native_protocols: n.protocols,
        inspectable_models: n.protocols.length ? models : []
      }
    })
    .sort((a, b) => a.id - b.id)
}

const VERIFIERS = [{ id: 'ikale', name: { en: 'Ikale fingerprint (Dubias)', zh: 'Ikale 数字指纹（Dubias）' }, models: [...CODEX_MODELS, 'gpt-5.5', 'gpt-5.6-luna', 'gpt-4o', 'claude-sonnet-4-5', 'claude-opus-4-1', 'gemini-2.5-pro'] }]

// ---- configuration

let version = 2
let updatedAt = Math.floor(Date.now() / 1000) - 7200
let config: any = {
  enabled: true,
  verifier: 'ikale',
  rounds: 3,
  schedule_mode: 'every',
  every: '24h',
  cron: '',
  trigger_on_add: false,
  auto_disable_on_mismatch: false,
  // default (#1): every eligible account, three codex models; vip (#2): openai-main only.
  groups: [
    { group_id: 1, scope: 'all', account_ids: [], models: ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-astra'] },
    { group_id: 2, scope: 'accounts', account_ids: [19], models: ['gpt-4o'] }
  ],
  accounts: {
    '29': { mode: 'custom', models: CODEX_MODELS },
    '21': { mode: 'custom', models: ['claude-sonnet-4-5'] },
    '13': { mode: 'exempt', models: [] }
  }
}

// ---- results: the latest verdict of an (account, model); a target without one is pending

const unix = (offset = 0) => Math.floor(Date.now() / 1000) + offset
const cand = (pairs: Array<[string, number]>) => pairs.map(([model, probability]) => ({ model, probability, score: Math.round(probability * 1000) / 10 }))

interface Verdict {
  state: 'matched' | 'mismatched' | 'running' | 'error'
  top_model: string
  top_probability: number
  top_candidates: Array<{ model: string; probability: number; score: number }>
  message: string
  checked_at: number
}

const matched = (model: string, p: number, rest: Array<[string, number]>, ago: number): Verdict => ({
  state: 'matched',
  top_model: model,
  top_probability: p,
  top_candidates: cand([[model, p], ...rest]),
  message: '',
  checked_at: unix(-ago)
})

const verdicts = new Map<string, Verdict>([
  ['30|gpt-6.3-astra', matched('gpt-6.3-astra', 0.981, [['gpt-6.2-astra', 0.014], ['gpt-6-astra', 0.003]], 720)],
  ['30|gpt-6.2-astra', matched('gpt-6.2-astra', 0.964, [['gpt-6.3-astra', 0.021], ['gpt-6-astra', 0.009]], 720)],
  ['30|gpt-6-astra', matched('gpt-6-astra', 0.94, [['gpt-6.1-terra', 0.034], ['gpt-6.2-astra', 0.015]], 720)],
  [
    '29|gpt-6.3-astra',
    { state: 'mismatched', top_model: 'gpt-5.5', top_probability: 0.912, top_candidates: cand([['gpt-5.5', 0.912], ['gpt-5.6-luna', 0.061], ['gpt-4o', 0.019]]), message: '', checked_at: unix(-1080) }
  ],
  ['29|gpt-6.2-astra', matched('gpt-6.2-astra', 0.968, [['gpt-6.3-astra', 0.021], ['gpt-6-astra', 0.007]], 1080)],
  ['29|gpt-6-astra', matched('gpt-6-astra', 0.943, [['gpt-6.1-terra', 0.034], ['gpt-6.2-astra', 0.015]], 1080)],
  ['21|claude-sonnet-4-5', { state: 'error', top_model: '', top_probability: 0, top_candidates: [], message: 'upstream 429 rate_limit_error / 上游限流', checked_at: unix(-3600) }]
])

interface Target {
  account: ReturnType<typeof catalogAccounts>[number]
  model: string
  source: 'account' | 'group'
  source_group_ids: number[]
  verifier: string
}

/** The (account, model) pairs the configuration covers: an override first, else the union of its groups' rules. */
function targets(): Target[] {
  const out: Target[] = []
  for (const a of catalogAccounts()) {
    if (!a.native_protocols.length) continue
    const o = config.accounts?.[String(a.id)]
    if (o?.mode === 'exempt') continue
    if (o?.mode === 'custom') {
      for (const m of o.models) if (a.inspectable_models.includes(m)) out.push({ account: a, model: m, source: 'account', source_group_ids: [], verifier: o.verifier || config.verifier })
      continue
    }
    const byModel = new Map<string, { groups: number[]; verifier: string }>()
    for (const r of config.groups ?? []) {
      if (!a.group_ids.includes(r.group_id) || (r.scope === 'accounts' && !r.account_ids.includes(a.id))) continue
      for (const m of r.models) {
        if (!a.inspectable_models.includes(m)) continue
        const cur = byModel.get(m) ?? { groups: [] as number[], verifier: r.verifier || config.verifier }
        cur.groups.push(r.group_id)
        byModel.set(m, cur)
      }
    }
    for (const [m, v] of byModel) out.push({ account: a, model: m, source: 'group', source_group_ids: v.groups, verifier: v.verifier })
  }
  return out
}

const key = (id: number, model: string) => `${id}|${model}`

function resultOf(t: Target) {
  const v = verdicts.get(key(t.account.id, t.model))
  return {
    account_id: t.account.id,
    account_name: t.account.name,
    plugin_key: t.account.plugin_key,
    account_type: t.account.type,
    account_status: t.account.status,
    native_protocol: t.account.native_protocols[0] ?? '',
    source: t.source,
    source_group_ids: t.source_group_ids,
    model: t.model,
    verifier: t.verifier,
    state: v?.state ?? 'pending',
    top_model: v?.top_model ?? '',
    top_probability: v?.top_probability ?? 0,
    probability_status: v && v.top_model ? 'calibrated' : '',
    top_candidates: v?.top_candidates ?? [],
    rounds_completed: v && v.state !== 'running' && v.top_model ? config.rounds : 0,
    message: v?.message ?? '',
    checked_at: v?.state === 'running' ? 0 : (v?.checked_at ?? 0)
  }
}

type Row = ReturnType<typeof resultOf>
const ORDER: Record<string, number> = { mismatched: 0, error: 1, running: 2, pending: 3, matched: 4 }

function statsOf(rows: Row[]) {
  const s = { total: rows.length, matched: 0, mismatched: 0, pending: 0, running: 0, error: 0 }
  for (const r of rows) s[r.state as keyof typeof s]++
  return s
}

on('GET', '/p/modelcheck/verifiers', () => ({ items: VERIFIERS }))
on('GET', '/p/modelcheck/catalog', () => ({ groups: groups.map((g) => ({ id: g.id, name: g.name })), accounts: catalogAccounts() }))
on('GET', '/p/modelcheck/config', () => ({ version, updated_at: updatedAt, config }))
on('PUT', '/p/modelcheck/config', (req) => {
  if (Number(req.body?.version) !== version) return fail(409, 'conflict', 'the configuration was changed meanwhile, reload it / 配置已被修改，请刷新后重试')
  const c = req.body?.config
  if (c?.schedule_mode === 'cron' && String(c.cron ?? '').trim().split(/\s+/).length !== 5)
    return fail(400, 'invalid_argument', 'invalid request / 请求参数不正确', { fields: [{ field: 'config.cron', code: 'invalid', message: 'a cron expression has 5 fields / Cron 表达式需要 5 段' }] })
  config = c
  version++
  updatedAt = unix()
  return { version, updated_at: updatedAt, config }
})
on('PUT', '/p/modelcheck/accounts/override', (req) => {
  const b = req.body ?? {}
  const id = Number(b.account_id)
  if (!id || !['follow', 'custom', 'exempt'].includes(b.mode)) return fail(400, 'invalid_argument', 'invalid request / 请求参数不正确')
  const accountsCfg = { ...(config.accounts ?? {}) }
  if (b.mode === 'follow') delete accountsCfg[String(id)]
  else accountsCfg[String(id)] = { mode: b.mode, models: b.mode === 'custom' ? (b.models ?? []) : [] }
  config = { ...config, accounts: accountsCfg }
  version++
  updatedAt = unix()
  return { version, updated_at: updatedAt, override: accountsCfg[String(id)] ?? null }
})
on('GET', '/p/modelcheck/results', (req) => {
  const q = req.query
  const text = String(q.q ?? '').trim().toLowerCase()
  const all = targets().map(resultOf)
  const rows = all
    .filter(
      (r) =>
        (!q.account_id || r.account_id === Number(q.account_id)) &&
        (!q.group_id || catalogAccounts().find((a) => a.id === r.account_id)?.group_ids.includes(Number(q.group_id))) &&
        (!text || r.account_name.toLowerCase().includes(text) || String(r.account_id) === text) &&
        (!q.model || r.model === q.model)
    )
    .sort((a, b) => ORDER[a.state] - ORDER[b.state] || a.account_id - b.account_id || a.model.localeCompare(b.model))
  const shown = q.state ? rows.filter((r) => r.state === q.state) : rows
  const page = Math.max(1, Number(q.page || 1))
  const size = Math.min(200, Math.max(1, Number(q.page_size || 50)))
  return { stats: statsOf(rows), items: shown.slice((page - 1) * size, page * size), page: { page, page_size: size, total: shown.length } }
})
on('GET', '/p/modelcheck/summary', (req) => {
  const ids = new Set(String(req.query.account_ids ?? '').split(',').map(Number))
  const out: Record<string, unknown> = {}
  for (const id of ids) {
    const rows = targets().filter((t) => t.account.id === id).map(resultOf)
    if (!rows.length) continue
    out[id] = {
      ...statsOf(rows),
      source: rows[0].source,
      checked_at: Math.max(0, ...rows.map((r) => r.checked_at)),
      models: rows.map((r) => ({ model: r.model, state: r.state, top_model: r.top_model, top_probability: r.top_probability }))
    }
  }
  return { accounts: out }
})
on('GET', '/p/modelcheck/mismatched', () => {
  const ids = [...new Set(targets().map(resultOf).filter((r) => r.state === 'mismatched').map((r) => r.account_id))].sort((a, b) => a - b)
  return { count: ids.length, account_ids: ids.slice(0, 500) }
})
on('POST', '/p/modelcheck/run', (req) => {
  const b = req.body ?? {}
  const ids = new Set<number>((b.account_ids ?? []).map(Number))
  const group = Number(b.group_id) || 0
  const models = new Set<string>(b.models ?? [])
  const picked = targets().filter(
    (t) =>
      (!ids.size || ids.has(t.account.id)) &&
      (!group || t.account.group_ids.includes(group)) &&
      (!models.size || models.has(t.model)) &&
      (!b.state || resultOf(t).state === b.state) &&
      verdicts.get(key(t.account.id, t.model))?.state !== 'running'
  )
  for (const t of picked) {
    const k = key(t.account.id, t.model)
    const before = verdicts.get(k)
    verdicts.set(k, { ...(before ?? { top_model: '', top_probability: 0, top_candidates: [], message: '', checked_at: 0 }), state: 'running' })
    // Settles as matched, except a mismatch already seen (the account still serves another model).
    setTimeout(() => {
      verdicts.set(
        k,
        before?.state === 'mismatched'
          ? { ...before, checked_at: unix() }
          : matched(t.model, 0.9 + Math.round(Math.random() * 80) / 1000, t.account.inspectable_models.filter((m) => m !== t.model).slice(0, 2).map((m, i): [string, number] => [m, 0.012 / (i + 1)]), 0)
      )
    }, 4000)
  }
  if (!picked.length && ids.size) {
    return fail(400, 'not_configured', 'no model is configured to verify on this account; add a group rule or set account models first / 该账号尚未配置检测规则，请先在账号详情「模型检测」或「检测配置」中选择要检测的模型')
  }
  return { queued: picked.length }
})

let nextProbeId = 1
const activeProbes = new Map<number, any>()

on('POST', '/p/modelcheck/probe', (req) => {
  const b = req.body ?? {}
  const accountId = Number(b.account_id)
  const modelName = String(b.model ?? '').trim()
  if (!accountId || !modelName) return fail(400, 'invalid_argument', 'account_id and model are required')
  const acct = catalogAccounts().find((a) => a.id === accountId)
  if (!acct) return fail(404, 'not_found', 'account not found')
  if (!acct.native_protocols.length) return fail(400, 'no_native_protocol', 'the account has no native chat protocol / 该账号不支持原生对话协议，无法进行指纹检测')
  const id = nextProbeId++
  const item: any = {
    id,
    account_id: accountId,
    model: modelName,
    verifier: 'ikale',
    protocol: acct.native_protocols[0],
    state: 'running',
    latency_ms: 0,
    top_model: '',
    top_probability: 0,
    probability_status: '',
    top_candidates: [],
    valid_samples: 0,
    reference_built_at: '2026-12-14T11:57:33.071Z',
    message: ''
  }
  activeProbes.set(id, item)
  setTimeout(() => {
    const cur = activeProbes.get(id)
    if (!cur || cur.state !== 'running') return
    const isMismatch = accountId === 29 && modelName === 'gpt-6.3-astra'
    const top = isMismatch ? 'gpt-5.6-luna' : modelName
    const p = isMismatch ? 0.994 : 0.962
    Object.assign(cur, {
      state: isMismatch ? 'mismatched' : 'matched',
      latency_ms: 1840,
      top_model: top,
      top_probability: p,
      probability_status: 'reference_calibrated',
      top_candidates: cand([[top, p], ['gpt-5.5', 1 - p]]),
      valid_samples: 3,
      checked_at: unix(),
      trace: {
        analysis: 'scored',
        valid_samples: 3,
        samples: [1, 2, 3].map((n) => ({
          expected_count: 200,
          attempts: [
            {
              outcome: 'ok',
              elapsed_ms: 1400 + n * 120,
              finish_reason: 'stop',
              input_tokens: 96,
              output_tokens: 612,
              text: Array.from({ length: 20 }, (_, i) => (i * 17 + n * 13) % 1000).join(', '),
              text_bytes: 94,
              diagnostic: { parsed_numbers: 200, minimum_numbers: 110, accepted: true, raw_out_of_range_count: 0 }
            }
          ]
        }))
      }
    })
  }, 1500)
  return item
})

on('GET', '/p/modelcheck/probes', (req) => {
  const accountId = Number(req.query.account_id)
  const ids = String(req.query.ids ?? '')
    .split(',')
    .map(Number)
    .filter((n) => n > 0)
  return { items: ids.map((id) => activeProbes.get(id)).filter((it) => it && it.account_id === accountId) }
})

on('POST', '/p/modelcheck/probe/cancel', (req) => {
  const b = req.body ?? {}
  const accountId = Number(b.account_id)
  const ids: number[] = (b.ids ?? []).map(Number)
  let canceled = 0
  for (const id of ids) {
    const it = activeProbes.get(id)
    if (it && it.account_id === accountId && it.state === 'running') {
      it.state = 'canceled'
      canceled++
    }
  }
  return { canceled }
})
