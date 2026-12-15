// End-to-end billing load test of #50 (design §6.3 step 2): one API key (one
// user) at a constant arrival rate against the core's gateway, the upstream
// being next/deploy/mock-upstream. See ../README.md for the stack and the
// pass criteria.
//
//   k6 run -e BASE_URL=http://127.0.0.1:8090 -e API_KEY=sk-... -e SCENARIO=steady -e RPM=20000 billing.js
//
// Environment:
//   BASE_URL      gateway base URL (required)
//   API_KEY       client API key; comma-separated for several keys (round robin)
//   SCENARIO      steady (default) | step | smoke
//   RPM           requests per minute for steady and smoke (default 20000; smoke 300)
//   DURATION      steady/smoke duration (default 30m; smoke 1m)
//   STEPS         step scenario: comma-separated RPM levels (default 5000,10000,20000,30000,40000)
//   STEP_DURATION step scenario: time per level (default 5m)
//   ENDPOINT      anthropic (default, POST /v1/messages) | openai (POST /v1/chat/completions)
//   MODEL         model name (default claude-sonnet-4-5)
//   MEDIAN_MS     median upstream duration asked of the mock (default 2000)
//   ERROR_RATE    share of requests the mock answers with ERROR_STATUS (default 0)
//   ERROR_STATUS  status of those (default 529 for anthropic, 500 for openai; 429 also useful)
//   MAX_VUS       ceiling of virtual users (default RPM/60 × 4 × MEDIAN_MS/1000, at least 100)
//
// The mock reads its behaviour from metadata.mock_status / metadata.mock_delay_ms
// in the body (mock-upstream main.go, rule 4); both protocols pass metadata through.
import http from 'k6/http'
import { check } from 'k6'
import { Counter, Rate, Trend } from 'k6/metrics'

const env = (k, d) => (__ENV[k] === undefined || __ENV[k] === '' ? d : __ENV[k])
const BASE_URL = env('BASE_URL', '')
const KEYS = env('API_KEY', '').split(',').map((s) => s.trim()).filter(Boolean)
const SCENARIO = env('SCENARIO', 'steady')
const ENDPOINT = env('ENDPOINT', 'anthropic')
const MODEL = env('MODEL', 'claude-sonnet-4-5')
const MEDIAN_MS = Number(env('MEDIAN_MS', '2000'))
const ERROR_RATE = Number(env('ERROR_RATE', '0'))
const ERROR_STATUS = Number(env('ERROR_STATUS', ENDPOINT === 'openai' ? '500' : '529'))
const RPM = Number(env('RPM', SCENARIO === 'smoke' ? '300' : '20000'))
const DURATION = env('DURATION', SCENARIO === 'smoke' ? '1m' : '30m')
const STEPS = env('STEPS', '5000,10000,20000,30000,40000').split(',').map(Number)
const STEP_DURATION = env('STEP_DURATION', '5m')

if (!BASE_URL || KEYS.length === 0) throw new Error('BASE_URL and API_KEY are required')

const peak = SCENARIO === 'step' ? Math.max(...STEPS) : RPM
const maxVUs = Number(env('MAX_VUS', String(Math.max(100, Math.ceil((peak / 60) * 4 * (MEDIAN_MS / 1000))))))
// VUs started up front: about twice the concurrency at the peak (the mean
// duration is 1.13 × the median, plus the gateway).
// Starting them during the run is slow enough that a jump to the next level
// drops iterations (k6 dropped_iterations), so the client, not the core,
// would miss the target rate.
const preVUs = Math.min(maxVUs, Math.max(100, Math.ceil((peak / 60) * 2 * (MEDIAN_MS / 1000))))

function scenarios() {
  if (SCENARIO === 'step') {
    // ramping-arrival-rate in requests per minute: jump to each level, hold it.
    const stages = []
    for (const rpm of STEPS) stages.push({ target: rpm, duration: '10s' }, { target: rpm, duration: STEP_DURATION })
    return {
      step: { executor: 'ramping-arrival-rate', startRate: STEPS[0], timeUnit: '1m', preAllocatedVUs: preVUs, maxVUs, stages }
    }
  }
  return {
    [SCENARIO]: { executor: 'constant-arrival-rate', rate: RPM, timeUnit: '1m', duration: DURATION, preAllocatedVUs: preVUs, maxVUs }
  }
}

export const options = {
  scenarios: scenarios(),
  discardResponseBodies: true,
  // Pass criterion 1 (design §6.3): no 503 at all in the steady state; the
  // others are reported, not enforced (error injection makes 5xx expected).
  thresholds: SCENARIO === 'steady' ? { status_503: ['count==0'], billing_busy: ['count==0'] } : {},
  summaryTrendStats: ['avg', 'p(50)', 'p(90)', 'p(99)', 'max']
}

const status503 = new Counter('status_503')
const status402 = new Counter('status_402')
const status429 = new Counter('status_429')
const billingBusy = new Counter('billing_busy')
const completed = new Counter('completed_ok')
const okRate = new Rate('ok_rate')
const duration = new Trend('request_ms', true)

/** A duration around MEDIAN_MS: log-normal with σ = 0.5, so half the requests are faster than the median. */
function upstreamDelay() {
  const u1 = Math.random() || 1e-9
  const u2 = Math.random()
  const z = Math.sqrt(-2 * Math.log(u1)) * Math.cos(2 * Math.PI * u2)
  return Math.max(50, Math.round(MEDIAN_MS * Math.exp(0.5 * z)))
}

function request() {
  const metadata = { mock_delay_ms: upstreamDelay() }
  if (ERROR_RATE > 0 && Math.random() < ERROR_RATE) metadata.mock_status = ERROR_STATUS
  const messages = [{ role: 'user', content: 'load test ' + __VU + '-' + __ITER }]
  if (ENDPOINT === 'openai') {
    return { path: '/v1/chat/completions', body: { model: MODEL, stream: true, stream_options: { include_usage: true }, max_tokens: 64, messages, metadata } }
  }
  return { path: '/v1/messages', body: { model: MODEL, stream: true, max_tokens: 64, messages, metadata } }
}

export default function () {
  const key = KEYS[(__VU + __ITER) % KEYS.length]
  const { path, body } = request()
  const headers = { 'content-type': 'application/json', authorization: 'Bearer ' + key, 'x-api-key': key, 'anthropic-version': '2023-06-01' }
  // Error bodies are kept to tell "billing is busy" apart from other 503s.
  const res = http.post(BASE_URL + path, JSON.stringify(body), { headers, responseType: 'text', tags: { endpoint: ENDPOINT } })
  duration.add(res.timings.duration)
  const ok = res.status === 200
  okRate.add(ok)
  if (ok) completed.add(1)
  if (res.status === 503) {
    status503.add(1)
    if (String(res.body || '').includes('billing is busy')) billingBusy.add(1)
  }
  if (res.status === 402) status402.add(1)
  if (res.status === 429) status429.add(1)
  check(res, { 'status 200': (r) => r.status === 200 })
}

// completed_ok is the number to compare with the usage rows of the user
// (pass criterion 3): SELECT count(*) FROM usage_logs WHERE api_key_id = ... AND created_at >= <start>.
