import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildTraceListURL, buildTraceMetricsURL, callDecodeTokPerS, computeTrendGeometry,
  deriveErrorKind, entryLabel, errorKindLabel, formatPercent,
  formatTokPerS, reasonLabel, sortTraceRows, streamErrorLabel,
  streamLabel, traceTTFT,
} from '../src/traceMetrics.js'

test('exact Trace ID search drops stale owner, window, bucket and drill-down filters', () => {
  const id = 'a1'.repeat(16)
  const url = buildTraceListURL({
    query: id.toUpperCase(),
    window: '1h',
    owner: '1001',
    entry: 'chat',
    filter: 'failed',
    errorKind: 'timeout',
    stage: 'ollama.chat',
    bucket: { start: '2026-12-10T10:00:00Z', end: '2026-12-10T11:00:00Z' },
    sort: 'slowest',
  })
  assert.equal(url, '/v1/traces?id=' + id)
})

test('list and metrics URL builders encode bucket range and drill-down parameters', () => {
  const listURL = buildTraceListURL({
    window: '24h',
    owner: '1002',
    entry: 'scheduled_prompt',
    filter: 'failed',
    errorKind: 'upstream',
    stage: 'ollama.chat',
    bucket: { start: '2026-12-10T10:00:00Z', end: '2026-12-10T11:00:00Z' },
    sort: 'ttft_desc',
  })
  const parsed = new URL('https://example.test' + listURL)
  assert.equal(parsed.pathname, '/v1/traces')
  assert.equal(parsed.searchParams.get('window'), null)
  assert.equal(parsed.searchParams.get('from'), '2026-12-10T10:00:00Z')
  assert.equal(parsed.searchParams.get('to'), '2026-12-10T11:00:00Z')
  assert.equal(parsed.searchParams.get('owner'), '1002')
  assert.equal(parsed.searchParams.get('entry'), 'scheduled_prompt')
  assert.equal(parsed.searchParams.get('outcome'), 'error')
  assert.equal(parsed.searchParams.get('error_kind'), 'upstream')
  assert.equal(parsed.searchParams.get('stage'), 'ollama.chat')
  assert.equal(parsed.searchParams.get('sort'), 'ttft_desc')

  const metricsURL = buildTraceMetricsURL({ window: '6h', owner: '1002', entry: 'chat' })
  assert.equal(metricsURL, '/v1/traces/metrics?window=6h&owner=1002&entry=chat')
})

test('allowlisted labels degrade safely and never echo arbitrary text', () => {
  assert.equal(entryLabel('scheduled_prompt'), '定时问答')
  assert.equal(entryLabel(''), '—')
  assert.equal(entryLabel('private'), '历史/未知')
  assert.equal(streamLabel('sse'), '流式 SSE')
  assert.equal(streamLabel('private'), '历史/未知')
  assert.equal(streamErrorLabel('client_disconnected'), '客户端断流')
  assert.equal(streamErrorLabel('private'), '流式异常')
  assert.equal(errorKindLabel('stream_failed'), '流式交付失败')
  assert.equal(errorKindLabel('private'), '未知异常')
  assert.equal(reasonLabel('task_plan'), '任务识别')
  assert.equal(reasonLabel('suggestions'), '建议生成')
  assert.equal(reasonLabel('context_summary'), '上下文摘要')
  assert.equal(reasonLabel('private'), '默认路由')
  assert.equal(formatPercent(0.125), '12.5%')
  assert.equal(formatPercent(null), '—')
  assert.equal(formatTokPerS(42.34), '42.3 tok/s')
  assert.equal(formatTokPerS(null), '—')
  assert.equal(callDecodeTokPerS({ output_tokens: 40, eval_us: 500000, estimated: false }), 80)
  assert.equal(callDecodeTokPerS({ output_tokens: 40, eval_us: 0, estimated: false }), null)
  assert.equal(callDecodeTokPerS({ output_tokens: 40, estimated: false }), null)
  assert.equal(callDecodeTokPerS({ output_tokens: 40, eval_us: 500000, estimated: true }), null)
  assert.equal(callDecodeTokPerS({ output_tokens: 0, eval_us: 500000, estimated: false }), null)
})

test('deriveErrorKind, traceTTFT and sortTraceRows match backend semantics', () => {
  assert.equal(deriveErrorKind({ status: 200, stream_error: 'write_failed' }), 'stream_failed')
  assert.equal(deriveErrorKind({ status: 200, task_status: 'failed' }), 'task_failed')
  assert.equal(deriveErrorKind({ status: 429, model_calls: [{ failure: 'budget' }] }), 'budget')
  assert.equal(deriveErrorKind({ status: 502, model_calls: [{ ok: false, failure: 'not_ready' }] }), 'not_ready')
  assert.equal(deriveErrorKind({ status: 0 }), '')

  assert.deepEqual(traceTTFT({ first_answer_us: 150000, model_calls: [{ ttft_us: 90000 }] }), {
    value: 150000, source: 'first_answer',
  })
  assert.deepEqual(traceTTFT({ model_calls: [{ ttft_us: 90000 }, { ttft_us: 120000 }] }), {
    value: 120000, source: 'model_ttft',
  })
  assert.equal(traceTTFT({}), null)

  const sorted = sortTraceRows([
    { trace_id: 'a', start: '2026-12-10T10:00:00Z', status: 200, duration_us: 100, first_answer_us: 50 },
    { trace_id: 'b', start: '2026-12-10T10:01:00Z', status: 200, duration_us: 500, first_answer_us: 20 },
    { trace_id: 'c', start: '2026-12-10T10:02:00Z', status: 0, duration_us: 999 },
  ], 'slowest')
  assert.deepEqual(sorted.map(r => r.trace_id), ['b', 'a', 'c'])
})

test('computeTrendGeometry handles empty, sparse and dual-series buckets', () => {
  const empty = computeTrendGeometry([], 'volume')
  assert.equal(empty.bars.length, 0)
  assert.deepEqual(empty.primarySegments, [])
  assert.deepEqual(empty.secondarySegments, [])
  assert.equal(typeof empty.padT, 'number')
  assert.equal(typeof empty.padB, 'number')
  assert.equal(typeof empty.plotH, 'number')
  const buckets = [
    { start: '2026-12-10T10:00:00Z', end: '2026-12-10T11:00:00Z', total: 10, errors: 2, p95_duration_us: 500000, p95_first_answer_us: 120000, p95_ttft_us: 90000 },
    { start: '2026-12-10T11:00:00Z', end: '2026-12-10T12:00:00Z', total: 0, errors: 0, p95_duration_us: null, p95_first_answer_us: null, p95_ttft_us: null },
    { start: '2026-12-10T12:00:00Z', end: '2026-12-10T13:00:00Z', total: 20, errors: 0, p95_duration_us: 900000, p95_first_answer_us: 200000, p95_ttft_us: 160000 },
  ]
  const vol = computeTrendGeometry(buckets, 'volume')
  assert.equal(vol.maxValue, 20)
  assert.equal(vol.bars.length, 3)
  assert.ok(vol.bars[2].totalH > vol.bars[0].totalH)
  assert.ok(vol.bars[0].errH > 0 && vol.bars[2].errH === 0)

  const ttft = computeTrendGeometry(buckets, 'ttft')
  assert.equal(ttft.maxValue, 200000)
  assert.equal(ttft.points.length, 2)
  assert.equal(ttft.secondaryPoints.length, 2)
  assert.equal(ttft.primarySegments.length, 2) // gap at null middle bucket splits polyline
})
