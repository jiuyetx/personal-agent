// Pure helpers for trace metrics formatting, allowlisted labels, drill-down
// URL construction and SVG trend geometry. No external chart libraries.
import { stageLabel } from './traceUsage.js'

export const VALID_TRACE_ID = /^[0-9a-f]{32}$/
export const WINDOWS = [
  { value: '1h', label: '1 小时' },
  { value: '6h', label: '6 小时' },
  { value: '24h', label: '24 小时' },
  { value: '7d', label: '7 天' },
]

export const entryLabels = {
  chat: '对话',
  scheduled_prompt: '定时问答',
  task_action: '任务操作',
  unknown: '历史/未知',
}

export const streamLabels = {
  sse: '流式 SSE',
  json: '非流式 JSON',
  unknown: '历史/未知',
}

export const streamErrorLabels = {
  write_failed: '写入失败',
  client_disconnected: '客户端断流',
}

export const errorKindLabels = {
  timeout: '请求超时',
  cancelled: '请求取消',
  busy: '服务繁忙',
  budget: '预算拦截',
  upstream: '模型上游异常',
  not_ready: '模型未就绪',
  interrupted: '输出中断',
  policy_denied: '策略拒绝',
  task_failed: '任务失败',
  stream_failed: '流式交付失败',
  internal: '内部错误',
  invalid: '参数无效',
  unauthenticated: '未登录',
  forbidden: '禁止访问',
  not_found: '资源不存在',
  conflict: '版本冲突',
}

export const tierLabels = {
  primary: '主模型',
  fast: '快速模型',
  codex: 'Codex',
  codex_fast: 'Codex Fast',
  local: '本地模型',
}

export const reasonLabels = {
  short: '简短首问',
  complex: '复杂问题',
  context: '多轮上下文',
  task_plan: '任务识别',
  suggestions: '建议生成',
  context_summary: '上下文摘要',
  summarize: '摘要压缩',
  rewrite: '改写',
  choose: '选择',
  compose: '起草',
  coach: '辅导',
  mail: '邮件整理',
  goal_plan: '目标规划',
  interest: '兴趣简报',
}

const pick = (map, key, fallback) => Object.hasOwn(map, key) ? map[key] : fallback

export const entryLabel = key => key ? pick(entryLabels, key, '历史/未知') : '—'
export const streamLabel = key => key ? pick(streamLabels, key, '历史/未知') : '—'
export const streamErrorLabel = key => key ? pick(streamErrorLabels, key, '流式异常') : '—'
export const errorKindLabel = key => key ? pick(errorKindLabels, key, '未知异常') : '—'
export const tierLabel = key => pick(tierLabels, key, '主模型')
export const reasonLabel = key => pick(reasonLabels, key, '默认路由')
export { stageLabel }

export function formatPercent(rate) {
  if (!Number.isFinite(rate)) return '—'
  return (rate * 100).toFixed(1) + '%'
}

export function formatTokPerS(value) {
  if (!Number.isFinite(value) || value <= 0) return '—'
  return value.toFixed(1) + ' tok/s'
}

export function callDecodeTokPerS(call) {
  if (!call || call.estimated) return null
  const out = call.output_tokens
  const evalUS = call.eval_us
  if (!Number.isFinite(out) || out <= 0 || !Number.isFinite(evalUS) || evalUS <= 0) return null
  return out / (evalUS / 1e6)
}

export function formatBucketRange(startISO, endISO, bucketSeconds) {
  const start = new Date(startISO)
  const end = new Date(endISO)
  if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) return '—'
  const pad = n => String(n).padStart(2, '0')
  const hm = d => `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`
  const md = d => `${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`
  if (bucketSeconds >= 21600) {
    return `${md(start)} ${hm(start)}–${hm(end)} UTC`
  }
  return `${hm(start)}–${hm(end)} UTC`
}

export function formatBucketTick(iso, bucketSeconds) {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const pad = n => String(n).padStart(2, '0')
  if (bucketSeconds >= 21600) {
    return `${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`
  }
  return `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`
}

// Map UI filter dropdown values onto backend /v1/traces outcome allowlist.
const serverOutcomeMap = {
  ok: 'ok',
  failed: 'error',
  pending: 'incomplete',
  fallback: 'fallback',
  budget: 'budget',
  denied: 'policy_denied',
  slow: 'slow',
}

// Exact 32-char Trace ID searches must drop owner, window and drill-down
// filters so operators can always locate any trace within 7-day retention.
export function buildTraceListURL({
  query = '',
  window: win = '24h',
  owner = '',
  entry = '',
  filter = '',
  errorKind = '',
  stage = '',
  bucket = null,
  sort = 'recent',
  limit = 100,
} = {}) {
  const trimmed = (query ?? '').trim().toLowerCase()
  if (trimmed && VALID_TRACE_ID.test(trimmed)) {
    return '/v1/traces?id=' + trimmed
  }
  const params = new URLSearchParams()
  if (bucket?.start && bucket?.end) {
    params.set('from', bucket.start)
    params.set('to', bucket.end)
  } else if (win) {
    params.set('window', win)
  }
  if (owner) params.set('owner', String(owner))
  if (entry) params.set('entry', entry)
  if (filter && Object.hasOwn(serverOutcomeMap, filter)) {
    params.set('outcome', serverOutcomeMap[filter])
  }
  if (errorKind) params.set('error_kind', errorKind)
  if (stage) params.set('stage', stage)
  if (sort && sort !== 'recent') params.set('sort', sort)
  if (limit && limit !== 100) params.set('limit', String(limit))
  const qs = params.toString()
  return qs ? '/v1/traces?' + qs : '/v1/traces'
}

export function buildTraceMetricsURL({ window: win = '24h', owner = '', entry = '' } = {}) {
  const params = new URLSearchParams()
  if (win) params.set('window', win)
  if (owner) params.set('owner', String(owner))
  if (entry) params.set('entry', entry)
  const qs = params.toString()
  return qs ? '/v1/traces/metrics?' + qs : '/v1/traces/metrics'
}

export function buildTraceOwnersURL({ window: win = '7d' } = {}) {
  return win ? '/v1/traces/owners?window=' + encodeURIComponent(win) : '/v1/traces/owners'
}

export function traceTTFT(row) {
  if (Number.isFinite(row?.first_answer_us) && row.first_answer_us > 0) {
    return { value: row.first_answer_us, source: 'first_answer' }
  }
  let best = 0
  for (const call of row?.model_calls ?? []) {
    if (Number.isFinite(call.ttft_us) && call.ttft_us > best) best = call.ttft_us
  }
  if (best > 0) return { value: best, source: 'model_ttft' }
  return null
}

export function deriveErrorKind(row) {
  if (!row?.status) return ''
  if (row.error_kind && Object.hasOwn(errorKindLabels, row.error_kind)) return row.error_kind
  if (row.stream_error) return 'stream_failed'
  if (row.task_status === 'failed' || row.task_status === 'stale') return 'task_failed'
  if (row.status < 400) return ''
  if (row.status === 403 && row.policy_decisions?.some(d => d.effect === 'deny')) return 'policy_denied'
  if (row.status === 429 && row.model_calls?.some(c => c.failure === 'budget')) return 'budget'
  if (row.status === 429) return 'busy'
  const lastFailed = [...(row.model_calls ?? [])].reverse().find(c => !c.ok && c.failure)?.failure
  if (row.status === 504) return lastFailed === 'cancelled' ? 'cancelled' : 'timeout'
  if (row.status === 502) {
    if (['not_ready', 'interrupted', 'timeout', 'cancelled', 'busy', 'budget'].includes(lastFailed)) return lastFailed
    return 'upstream'
  }
  return ({ 400: 'invalid', 401: 'unauthenticated', 403: 'forbidden', 404: 'not_found', 409: 'conflict' })[row.status] ?? 'internal'
}

export function sortTraceRows(rows, sort) {
  const list = [...rows]
  list.sort((a, b) => {
    if (sort === 'slowest') {
      const aDone = a.status ? 1 : 0
      const bDone = b.status ? 1 : 0
      if (aDone !== bDone) return bDone - aDone
      if ((b.duration_us ?? 0) !== (a.duration_us ?? 0)) return (b.duration_us ?? 0) - (a.duration_us ?? 0)
    } else if (sort === 'ttft_desc') {
      const at = traceTTFT(a)?.value ?? 0
      const bt = traceTTFT(b)?.value ?? 0
      if (bt !== at) return bt - at
    }
    return new Date(b.start).getTime() - new Date(a.start).getTime()
  })
  return list
}

export function computeTrendGeometry(buckets, mode, width = 720, height = 148) {
  const padL = 8
  const padR = 8
  const padT = 12
  const padB = 18
  const plotW = Math.max(1, width - padL - padR)
  const plotH = Math.max(1, height - padT - padB)
  const count = buckets?.length ?? 0
  if (!count) {
    return {
      maxValue: 0,
      padT,
      padB,
      plotH,
      bars: [],
      primarySegments: [],
      secondarySegments: [],
      points: [],
      secondaryPoints: [],
    }
  }
  const step = plotW / count
  const barW = Math.max(4, Math.min(28, step * 0.62))

  let maxValue = 0
  for (const b of buckets) {
    if (mode === 'volume') {
      maxValue = Math.max(maxValue, b.total ?? 0)
    } else if (mode === 'duration') {
      maxValue = Math.max(maxValue, b.p95_duration_us ?? 0)
    } else {
      maxValue = Math.max(maxValue, b.p95_first_answer_us ?? 0, b.p95_ttft_us ?? 0)
    }
  }
  const scaleMax = maxValue > 0 ? maxValue : 1
  const yFor = v => padT + plotH - (Math.max(0, v) / scaleMax) * plotH
  const xCenter = i => padL + step * i + step / 2

  const bars = buckets.map((b, i) => {
    const cx = xCenter(i)
    const totalVal = b.total ?? 0
    const errVal = b.errors ?? 0
    const totalH = maxValue > 0 ? (totalVal / scaleMax) * plotH : 0
    const errH = maxValue > 0 ? (errVal / scaleMax) * plotH : 0
    return {
      index: i,
      x: cx - barW / 2,
      cx,
      width: barW,
      slotX: padL + step * i,
      slotW: step,
      totalY: padT + plotH - totalH,
      totalH,
      errY: padT + plotH - errH,
      errH,
      bucket: b,
    }
  })

  const buildLine = getter => {
    const pts = []
    let segments = []
    let current = []
    buckets.forEach((b, i) => {
      const val = getter(b)
      if (Number.isFinite(val) && val > 0) {
        const pt = { index: i, x: xCenter(i), y: yFor(val), value: val, bucket: b }
        pts.push(pt)
        current.push(`${pt.x.toFixed(1)},${pt.y.toFixed(1)}`)
      } else if (current.length) {
        segments.push(current.join(' '))
        current = []
      }
    })
    if (current.length) segments.push(current.join(' '))
    return { pts, segments }
  }

  let primary = { pts: [], segments: [] }
  let secondary = { pts: [], segments: [] }
  if (mode === 'duration') {
    primary = buildLine(b => b.p95_duration_us)
  } else if (mode === 'ttft') {
    primary = buildLine(b => b.p95_first_answer_us)
    secondary = buildLine(b => b.p95_ttft_us)
  }

  return {
    maxValue,
    padT,
    padB,
    plotH,
    bars,
    primarySegments: primary.segments,
    secondarySegments: secondary.segments,
    points: primary.pts,
    secondaryPoints: secondary.pts,
  }
}
