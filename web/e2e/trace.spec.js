import { expect, test } from '@playwright/test'

const sample = {
  trace_id: 'a'.repeat(32), start: '2026-12-10T12:30:15Z', duration_us: 1700000, status: 200,
  spans: [{ stage: 'ollama.chat', duration_us: 1600000, offset_us: 1000, ok: true }],
}
const call = {
  tier: 'fast', reason: 'short', offset_us: 1000, duration_us: 19000, ok: false,
  failure: 'not_ready', input_tokens: 30, output_tokens: 0, estimated: true,
}
const rows = [
  { ...sample, model_calls: [call, { ...call, tier: 'primary', ok: true, fallback: true, failure: undefined,
    offset_us: 20000, duration_us: 1400000, ttft_us: 120000, estimated: false, cost_cny: 0.0012, output_tokens: 48 }] },
  { ...sample, trace_id: 'b'.repeat(32), status: 429, spans: [], model_calls: [{ ...call, failure: 'budget', input_tokens: 0 }] },
  { ...sample, trace_id: 'c'.repeat(32) },
  { ...sample, trace_id: 'd'.repeat(32), status: 0 },
]

test('operator can compare latency, route, partial cost and legacy traces on mobile', async ({ page }) => {
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({ json: rows }))
  await page.goto('/trace')
  const stats = page.getByLabel('当前列表统计')
  await expect(stats).toContainText('66.7%')
  await expect(stats).toContainText('计价覆盖 1 / 2 次')
  await expect(stats).toContainText('¥0.001200')
  await expect(stats).toContainText('含 1 次估算')
  const details = page.getByLabel('模型调用明细')
  await expect(details).toContainText('主模型 · 简短首问 · 回退')
  await expect(details).toContainText('首字 120.00 ms')
  await page.setViewportSize({ width: 360, height: 780 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360)
  const filter = page.getByLabel('筛选链路状态')
  await filter.selectOption('budget')
  await expect(details).toContainText('预算拦截')
  await expect(stats).toContainText('无可用价格')
  await filter.selectOption('fallback')
  await expect(stats).toContainText('已完成 1 条')
  await filter.selectOption('ok')
  await page.getByTitle('c'.repeat(32)).click()
  await expect(details).toHaveCount(0)
  await expect(page.getByText('执行时间线')).toBeVisible()
})

test('switching traces keeps only the selected ID and one copy button in the detail', async ({ page }) => {
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({ json: rows }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.goto('/trace')
  const detail = page.getByLabel('链路详情')
  for (const row of [rows[1], rows[2], rows[0], rows[1]]) {
    await page.getByTitle(row.trace_id).click()
    await expect(detail.locator('.tr-id code')).toHaveText([row.trace_id])
    await expect(detail.getByRole('button', { name: '复制 Trace ID' })).toHaveCount(1)
  }
})

test('architecture follows the selected request, reports partial usage and preserves the waterfall', async ({page}) => {
  const spans = ['session','validate','admission','history','ollama.chat','commit'].map((stage,i) => ({
    stage, duration_us:[240,75,12,5130,1600000,8700][i],
    offset_us:[0,240,315,327,5457,1605457][i], ok:true,
  }))
  const success = { ...rows[0], spans }
  const denied = { ...sample, trace_id: 'e'.repeat(32), status: 401, spans: [{...spans[0],ok:false}] }
  await page.route('**/v1/session', r => r.fulfill({json:{session_id:'operator',operator:true}}))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({json:[success,denied,...rows.slice(1)]}))
  await page.goto('/trace')
  const map = page.getByLabel('Personal Agent 架构图')
  const node = key => map.locator('[data-node="'+key+'"]')
  const usage = page.getByLabel('本次 Token 消耗')
  await expect(usage).toContainText('108 Token')
  await expect(usage).toContainText('输入 60')
  await expect(usage).toContainText('输出 48')
  await expect(usage).toContainText('含 1 次估算')
  await expect(node('context')).toContainText('13.83 ms')
  const path = label => map.getByRole('region',{name:label}).locator('[data-node]').evaluateAll(nodes => nodes.map(n => n.dataset.node))
  expect(await path('客户端接入')).toEqual(['ios','web','edge','api'])
  expect(await path('模型调用')).toEqual(['router','tunnel','relay','ollama'])
  expect(await path('后台与交付')).toEqual(['schedule','digest','workflow','feed'])
  await expect(node('api')).toHaveAttribute('data-state','hit')
  await expect(node('router')).toHaveAttribute('data-state','hit')
  for (const key of ['web','ios','edge','memory','tools','executor','device','email','calendar','actions','database',
    'knowledge','schedule','digest','workflow','feed','tunnel','relay','ollama']) {
    await expect(node(key)).toHaveAttribute('data-state','idle')
  }
  await node('email').click()
  await expect(page.getByLabel('节点详情', {exact:true})).toContainText('管理权限和用户确认')
  await node('router').click()
  await expect(page.getByLabel('节点详情', {exact:true})).toContainText('主模型 · 回退')
  await expect(page.getByLabel('节点详情', {exact:true})).toContainText('78 Token')
  for (const width of [1440, 1124, 1024, 915, 820, 768, 530, 390, 360, 320]) {
    await page.setViewportSize({width, height:900})
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
    expect(await map.locator('button').evaluateAll(nodes => nodes.filter(n => n.scrollWidth>n.clientWidth+1).map(n=>n.dataset.node))).toEqual([])
  }
  await page.getByRole('button',{name:'执行时间线'}).click()
  await expect(page.getByText('ollama.chat',{exact:true})).toBeVisible()
  await page.getByRole('button',{name:'架构图'}).click()
  await page.getByTitle(denied.trace_id).click()
  await expect(node('api')).toHaveAttribute('data-state','fail')
  await expect(node('identity')).toHaveAttribute('data-state','fail')
  await expect(node('router')).toHaveAttribute('data-state','idle')
  await expect(usage).toContainText('无用量记录')
  await page.getByTitle(rows[1].trace_id).click()
  await expect(usage).toContainText('0 Token')
  await expect(node('router')).toHaveAttribute('data-state','fail')
  await expect(node('router')).toContainText('预算拦截')
  await expect(node('ollama')).toHaveAttribute('data-state','idle')
  await page.getByTitle(rows[3].trace_id).click()
  await expect(usage).toContainText('无用量记录')
  await expect(page.getByText(/暂时只有开始记录/)).toBeVisible()
})

test('nested tools, device errors and direct memory writes highlight only recorded stages', async ({page}) => {
  const device = {...sample, spans:[
    {stage:'memory', offset_us:100, duration_us:200, ok:true},
    {stage:'device.roundtrip', offset_us:5000, duration_us:1500000, ok:false},
    {stage:'tools.loop', offset_us:1100, duration_us:1550000, ok:true},
    ...sample.spans,
  ]}
  const remember = {...sample, trace_id:'5'.repeat(32), spans:[
    {stage:'memory.remember', offset_us:200, duration_us:1300, ok:true},
    {stage:'commit', offset_us:1510, duration_us:2100, ok:true},
  ]}
  const failure = {...sample, trace_id:'6'.repeat(32), status:502,
    spans:[{...sample.spans[0],ok:false}], model_calls:[call]}
  await page.route('**/v1/session', r => r.fulfill({json:{session_id:'operator',operator:true}}))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({json:[device,remember,failure]}))
  await page.goto('/trace')
  const map = page.getByLabel('Personal Agent 架构图')
  const node = key => map.locator('[data-node="'+key+'"]')
  const detail = page.getByLabel('节点详情', {exact:true})
  await expect(node('memory')).toHaveAttribute('data-state','hit')
  await expect(node('tools')).toHaveAttribute('data-state','hit')
  await expect(node('router')).toContainText('1.600 s')
  await expect(node('device')).toHaveAttribute('data-state','fail')
  await expect(node('email')).toHaveAttribute('data-state','idle')
  await node('device').click()
  await expect(detail).toContainText('设备往返 · 失败')
  await page.getByRole('button',{name:'执行时间线'}).click()
  await expect(page.locator('.tr-stage b:first-child').first()).toHaveText('读取记忆')
  await expect(page.locator('.tr-stage code')).toHaveText(['memory','ollama.chat','tools.loop','device.roundtrip'])
  await page.getByRole('button',{name:'架构图'}).click()
  await page.getByTitle(remember.trace_id).click()
  await node('memory').click()
  await expect(detail).toContainText('保存记忆 · 成功')
  for (const key of ['router','tools','device','cost']) await expect(node(key)).toHaveAttribute('data-state','idle')
  await page.getByTitle(failure.trace_id).click()
  await expect(detail).toHaveCount(0)
  await expect(node('router')).toHaveAttribute('data-state','fail')
  for (const key of ['tunnel','relay','ollama']) await expect(node(key)).toHaveAttribute('data-state','idle')
  await node('router').click()
  await expect(detail).toContainText('模型推理 · 失败')
  await expect(detail).toContainText('快速模型 · 模型未就绪')
})

test('task failure, policy, retries and compensation stay distinct from HTTP success and legacy traces', async ({page}) => {
  const decision = {tool:'conversation.checklist', effect:'allow', reason:'approved', offset_us:400, duration_us:32}
  const failure = {
    ...sample, task_action:'retry', task_status:'failed', policy_decisions:[decision],
    spans:[
      { stage:'session', ok:true, offset_us:0, duration_us:100 },
      { stage:'task.render', ok:true, offset_us:500, duration_us:130 },
      { stage:'task.verify', ok:false, offset_us:660, duration_us:35 },
      { stage:'task.compensate', ok:true, offset_us:720, duration_us:54 },
    ],
    task_events:[
      {kind:'retry',attempt:2},
      {kind:'claim',step:1,attempt:1},
      {kind:'finish',step:1,attempt:1,code:'ok',duration_us:130},
      {kind:'claim',step:2,attempt:1},
      {kind:'finish',step:2,attempt:1,code:'no_data',duration_us:35},
      {kind:'claim',step:1,compensating:true,attempt:1},
      {kind:'compensate',step:1,compensating:true,attempt:1,code:'ok',duration_us:54},
      {kind:'compensated',compensating:true,code:'ok'},
    ].map((e,i) => ({...e,seq:i+1,at:sample.start})),
  }
  const pending = {...sample,trace_id:'3'.repeat(32),task_action:'create',task_status:'pending',
    policy_decisions:[{...decision,effect:'require_approval',reason:'approval_required'}],spans:[failure.spans[0]]}
  const denied = {...pending,trace_id:'4'.repeat(32),task_status:undefined,status:403,
    policy_decisions:[{...decision,effect:'deny',reason:'disabled'}]}
  await page.route('**/v1/session', r => r.fulfill({json:{session_id:'operator',operator:true}}))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({json:[failure,pending,denied,rows[2]]}))
  await page.goto('/trace')
  const stats = page.getByLabel('当前列表统计')
  await expect(stats).toContainText('33.3%')
  await expect(stats).toContainText('待审批或已关闭 1 条')
  await expect(page.getByTitle(failure.trace_id)).toContainText('任务失败 · HTTP 200')
  const map = page.getByLabel('Personal Agent 架构图')
  const node = key => map.locator('[data-node="'+key+'"]')
  const log = page.getByLabel('任务执行记录')
  const decisions = page.getByLabel('策略决策')
  const detail = page.getByLabel('节点详情', {exact:true})
  await expect(node('policy')).toContainText('允许')
  await node('policy').click()
  await expect(detail).toContainText('提取待办 · 审批通过')
  await expect(node('executor')).toHaveAttribute('data-state','fail')
  await node('executor').click()
  await expect(detail).toContainText('失败补偿 · 成功')
  await expect(detail).toContainText('重试 · 第 2 次')
  await expect(log.locator('li')).toHaveCount(8)
  await expect(log).toContainText('步骤 2 · 步骤结束 · 第 1 次 · 无可用数据')
  await expect(log).toContainText('补偿完成 · 成功')
  await expect(decisions).toContainText('32 μs')
  await expect(page.getByLabel('本次 Token 消耗')).toHaveCount(0)
  await page.setViewportSize({width:320,height:800})
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
  await page.getByRole('button',{name:'执行时间线'}).click()
  await expect(page.locator('.tr-stage code')).toHaveText(['session','policy','task.render','task.verify','task.compensate'])
  await expect(page.locator('.tr-waterfall')).toContainText('核验结果 · 失败')
  await page.getByRole('button',{name:'架构图'}).click()
  const filter = page.getByLabel('筛选链路状态')
  for (const value of ['retry','compensation']) {
    await filter.selectOption(value)
    await expect(page.locator('.tr-list button')).toHaveCount(1)
    await expect(page.getByTitle(failure.trace_id)).toBeVisible()
  }
  await filter.selectOption('failed')
  await expect(page.locator('.tr-list button')).toHaveCount(2)
  await filter.selectOption('denied')
  await expect(node('policy')).toHaveAttribute('data-state','fail')
  await expect(decisions).toContainText('未授权')
  await filter.selectOption('approval')
  await expect(node('policy')).toContainText('需审批')
  await expect(node('executor')).toHaveAttribute('data-state','idle')
  await expect(log).toHaveCount(0)
  await filter.selectOption('ok')
  await expect(node('policy')).toHaveAttribute('data-state','idle')
  await expect(decisions).toHaveCount(0)
})

test('model hops distinguish relay rejection, Ollama failure and successful fallback', async ({page}) => {
  const hop = (code, duration_us, http_status) => ({code, duration_us, http_status})
  const failure = {...sample, trace_id: '7'.repeat(32), status: 502,
    spans: [{...sample.spans[0], ok:false}], model_calls: [{
      ...call, model_path: {link:hop('ok',4100,502), relay:hop('ok',25), ollama:hop('http_error',4000,500)},
    }]}
  const fallback = {...sample, model_calls: [{
    ...call, model_path:{link:hop('ok',150,400), relay:hop('model_denied',18,400)},
  },{
    ...call, tier:'primary', ok:true, failure:undefined, fallback:true,
    model_path:{link:hop('ok',9800,200), relay:hop('ok',32), ollama:hop('ok',9500,200)},
  }]}
  const closed = {...failure, trace_id:'8'.repeat(32), model_calls:[{
    ...call, model_path:{link:hop('connection_refused',50)},
  }]}
  await page.route('**/v1/session', r => r.fulfill({json:{session_id:'operator',operator:true}}))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({json:[fallback,failure,closed,rows[2]]}))
  await page.setViewportSize({width:320,height:800})
  await page.goto('/trace')
  const map = page.getByLabel('Personal Agent 架构图')
  const node = key => map.locator('[data-node="'+key+'"]')
  const detail = page.getByLabel('节点详情', {exact:true})
  const calls = page.getByLabel('模型调用明细')
  await expect(node('tunnel')).toHaveAttribute('data-state','hit')
  await expect(node('relay')).toHaveAttribute('data-state','fail')
  await expect(node('ollama')).toHaveAttribute('data-state','hit')
  await node('relay').click()
  await expect(detail).toContainText('第 1 次 · 模型不在中继允许列表 · HTTP 400')
  await expect(detail).toContainText('第 2 次 · 成功')
  await expect(calls.locator('.tr-call').first()).not.toContainText('Ollama')
  await expect(calls).toContainText('主模型 · 简短首问 · 回退')
  await page.getByTitle(failure.trace_id).click()
  await expect(node('relay')).toHaveAttribute('data-state','hit')
  await expect(node('ollama')).toHaveAttribute('data-state','fail')
  await node('ollama').click()
  await expect(detail).toContainText('Ollama 返回 HTTP 错误 · HTTP 500')
  await page.getByRole('button',{name:'执行时间线'}).click()
  await expect(calls).toContainText('Ollama 返回 HTTP 错误 · HTTP 500')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
  await page.getByRole('button',{name:'架构图'}).click()
  await page.getByTitle(closed.trace_id).click()
  await expect(node('tunnel')).toHaveAttribute('data-state','fail')
  await expect(node('relay')).toHaveAttribute('data-state','idle')
  await expect(node('ollama')).toHaveAttribute('data-state','idle')
  await expect(calls).toContainText('连接被拒绝')
  await page.getByTitle(rows[2].trace_id).click()
  for (const key of ['tunnel','relay','ollama']) await expect(node(key)).toHaveAttribute('data-state','idle')
})

test('full-window metrics dashboard, bucket drill-down, error/slowest jump and 360px mobile layout', async ({ page }) => {
  const slowID = '1'.repeat(32)
  const errID = '2'.repeat(32)
  const remoteID = '9'.repeat(32)
  const b1Start = '2026-12-10T10:00:00Z'
  const b1End = '2026-12-10T11:00:00Z'
  const b2Start = '2026-12-10T11:00:00Z'
  const b2End = '2026-12-10T12:00:00Z'

  const listRows = [
    {
      trace_id: slowID, start: '2026-12-10T10:15:00Z', duration_us: 6200000, status: 200,
      owner: 1001, entry: 'chat', stream: 'sse', first_answer_us: 450000,
      spans: [
        { stage: 'context', offset_us: 0, duration_us: 30000, ok: true },
        { stage: 'tool.gmail_search', offset_us: 35000, duration_us: 200000, ok: true },
        { stage: 'ollama.chat', offset_us: 240000, duration_us: 5800000, ok: true },
        { stage: 'suggestions', offset_us: 6050000, duration_us: 100000, ok: true },
      ],
      model_calls: [
        { tier: 'primary', reason: 'context_summary', offset_us: 5000, duration_us: 25000, ok: true, input_tokens: 40, output_tokens: 15, estimated: false },
        { tier: 'primary', reason: 'context', offset_us: 250000, duration_us: 2000000, ttft_us: 310000, ok: true, input_tokens: 120, output_tokens: 80, estimated: false, cost_cny: 0.002 },
      ],
    },
    {
      trace_id: errID, start: '2026-12-10T11:20:00Z', duration_us: 1800000, status: 200,
      owner: 1002, entry: 'chat', stream: 'sse', stream_error: 'client_disconnected', error_kind: 'stream_failed',
      spans: [{ stage: 'ollama.chat', offset_us: 1000, duration_us: 1700000, ok: true }],
    },
  ]
  const remoteRow = {
    trace_id: remoteID, start: '2026-12-10T08:05:00Z', duration_us: 9500000, status: 502,
    owner: 1002, entry: 'scheduled_prompt', stream: 'json', error_kind: 'upstream',
    spans: [{ stage: 'ollama.chat', offset_us: 500, duration_us: 9400000, ok: false }],
  }

  const metricsFixture = win => ({
    meta: {
      window: win, from: b1Start, to: b2End, generated_at: b2End,
      bucket_seconds: 3600, sample_count: 14, malformed_lines: 2, incomplete_count: 1,
    },
    overview: {
      total: 15, completed: 14, ok: 11, errors: 2, error_rate: 2 / 14, incomplete: 1, stream_errors: 1,
      duration_us: { p50: 850000, p95: 6200000, p99: 9500000, max: 9500000, avg: 1900000, count: 14 },
      first_answer_us: { p50: 210000, p95: 450000, p99: 450000, max: 450000, count: 10, coverage: 10 / 14 },
      model_ttft_us: { p50: 150000, p95: 310000, p99: 310000, max: 310000, count: 10, coverage: 10 / 12 },
      fallback_count: 2, fallback_rate: 2 / 12, budget_blocked_count: 1, policy_denied_count: 0,
      tokens: {
        input: 1200, output: 640, total: 1840, actual_calls: 10, estimated_calls: 2,
        cost_cny: 0.0145, cost_complete: false, effective_output_tok_per_s: 42.5,
      },
    },
    buckets: [
      { start: b1Start, end: b1End, total: 9, errors: 0, error_rate: 0, p95_duration_us: 6200000, p95_first_answer_us: 450000, p95_ttft_us: 310000, fallback_count: 1, budget_count: 0 },
      { start: b2Start, end: b2End, total: 6, errors: 2, error_rate: 2 / 6, p95_duration_us: 9500000, p95_first_answer_us: 280000, p95_ttft_us: 190000, fallback_count: 1, budget_count: 1 },
    ],
    breakdowns: {
      errors: [
        { kind: 'stream_failed', count: 1, share: 0.5, latest_trace_id: errID },
        { kind: 'upstream', count: 1, share: 0.5, latest_trace_id: remoteID },
      ],
      stages: [
        { stage: 'ollama.chat', count: 12, error_count: 1, error_rate: 1 / 12, p50_us: 800000, p95_us: 5800000, max_us: 9400000 },
        { stage: 'tool.gmail_search', count: 3, error_count: 0, error_rate: 0, p50_us: 180000, p95_us: 200000, max_us: 200000 },
      ],
      tiers: [
        { tier: 'primary', calls: 10, error_count: 1, error_rate: 0.1, p50_duration_us: 900000, p95_duration_us: 5800000, p50_ttft_us: 150000, p95_ttft_us: 310000, fallback_count: 2, output_tokens: 600, cost_cny: 0.0145 },
      ],
      relay_hops: [
        { hop: 'link', calls: 12, error_count: 0, error_rate: 0, p95_duration_us: 5900000, top_codes: [] },
        { hop: 'relay', calls: 12, error_count: 1, error_rate: 1 / 12, p95_duration_us: 2000, top_codes: [{ code: 'model_denied', count: 1 }] },
        { hop: 'ollama', calls: 11, error_count: 1, error_rate: 1 / 11, p95_duration_us: 5800000, top_codes: [{ code: 'http_error', count: 1 }] },
      ],
      entries: [
        { entry: 'chat', total: 12, errors: 1, error_rate: 1 / 12, p95_duration_us: 6200000 },
        { entry: 'scheduled_prompt', total: 2, errors: 1, error_rate: 0.5, p95_duration_us: 9500000 },
      ],
    },
    slowest: [
      { trace_id: remoteID, start: remoteRow.start, entry: 'scheduled_prompt', status: 502, error_kind: 'upstream', duration_us: 9500000, slowest_stage: 'ollama.chat' },
      { trace_id: slowID, start: listRows[0].start, entry: 'chat', status: 200, duration_us: 6200000, first_answer_us: 450000, max_ttft_us: 310000, slowest_stage: 'ollama.chat' },
    ],
    recent_errors: [
      { trace_id: errID, start: listRows[1].start, entry: 'chat', status: 200, error_kind: 'stream_failed', duration_us: 1800000 },
    ],
  })

  const seenListURLs = []
  const seenMetricsURLs = []
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({
    json: [{ id: 1001, login: 'alice', traces: 10 }, { id: 1002, login: 'bob', traces: 4 }],
  }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => {
    const u = new URL(r.request().url())
    seenMetricsURLs.push(u.search)
    r.fulfill({ json: metricsFixture(u.searchParams.get('window') || '24h') })
  })
  await page.route(/\/v1\/traces(\?|$)/, r => {
    const u = new URL(r.request().url())
    seenListURLs.push(u.search)
    if (u.searchParams.get('id') === remoteID) {
      r.fulfill({ json: [remoteRow] })
      return
    }
    r.fulfill({ json: listRows })
  })

  await page.goto('/trace')

  // Verify full-window KPI cards (ok/(ok+errors) = 11/13 = 84.6% + excluded 1) & notices
  const kpis = page.getByLabel('全窗口监控总览')
  await expect(kpis).toContainText('84.6%')
  await expect(kpis).toContainText('待审批或已关闭 1 条，未计入成功率')
  await expect(kpis).toContainText('流式断流 1')
  await expect(kpis).toContainText('6.200 s')
  await expect(kpis).toContainText('450.00 ms')
  await expect(kpis).toContainText('模型 TTFT P95 310.00 ms')
  await expect(kpis).toContainText('42.5 tok/s')
  await expect(page.getByText(/当前窗口样本较少（14 条）/)).toBeVisible()
  await expect(page.getByText(/跳过 2 行格式异常记录/)).toBeVisible()

  // Verify detail shows new fields & TraceMap highlights context/email/feed from recorded stages
  const detail = page.getByLabel('链路详情')
  await expect(detail).toContainText('450.00 ms')
  await expect(detail).toContainText('流式 SSE')
  await expect(detail).toContainText('上下文摘要')
  const map = page.getByLabel('Personal Agent 架构图')
  await expect(map.locator('[data-node="context"]')).toHaveAttribute('data-state', 'hit')
  await expect(map.locator('[data-node="email"]')).toHaveAttribute('data-state', 'hit')
  await expect(map.locator('[data-node="feed"]')).toHaveAttribute('data-state', 'hit')

  // Window switching triggers updated metrics AND list requests with window=6h
  await page.getByRole('group', { name: '时间窗口' }).getByRole('button', { name: '6 小时' }).click()
  await expect.poll(() => seenMetricsURLs.some(s => s.includes('window=6h'))).toBe(true)
  await expect.poll(() => seenListURLs.some(s => s.includes('window=6h'))).toBe(true)

  // Client-side list status filter must NOT distort top full-window KPIs, and
  // clicking a recent error hidden from the filtered list must still open its detail.
  await page.getByLabel('筛选链路状态').selectOption('ok')
  await expect(page.locator('.tr-list button')).toHaveCount(1)
  await expect(kpis).toContainText('84.6%')
  await expect(kpis).toContainText('6.200 s')
  const diag = page.getByLabel('诊断拆解')
  await diag.getByRole('button', { name: /最近失败 \(1\)/ }).click()
  await diag.locator('.tr-quick-list button').first().click()
  await expect(detail.locator('.tr-id code')).toHaveText([errID])
  await expect(detail).toContainText('客户端断流')
  await page.getByLabel('筛选链路状态').selectOption('')

  // Clicking a stage row filters list to that stage
  await diag.getByRole('button', { name: '工具 · 搜索邮件' }).click()
  await expect(page.getByLabel('当前下钻筛选')).toContainText('阶段 工具 · 搜索邮件')
  await expect(page.locator('.tr-list button')).toHaveCount(1)
  await expect(page.getByTitle(slowID)).toBeVisible()
  await page.getByRole('button', { name: '清除全部' }).click()

  // Trend chart mode switch + bucket click drill-down
  await page.getByRole('group', { name: '趋势图指标切换' }).getByRole('button', { name: '首字 P95' }).click()
  await page.locator(`[data-bucket-start="${b2Start}"]`).click()
  await expect(page.getByLabel('当前下钻筛选')).toContainText('11:00–12:00 UTC')
  await expect.poll(() => seenListURLs.some(s => s.includes('from=2026-12-10T11') && s.includes('to=2026-12-10T12'))).toBe(true)

  // Clicking an error kind filters list
  await diag.locator('.tr-bar-list').getByRole('button', { name: /流式交付失败/ }).click()
  await expect(page.getByLabel('当前下钻筛选')).toContainText('异常 流式交付失败')
  await expect(page.locator('.tr-list button')).toHaveCount(1)
  await expect(page.getByTitle(errID)).toBeVisible()
  await page.getByRole('button', { name: '清除全部' }).click()

  // Clicking a slowest trace not in current list fetches it directly and shows detail (including scheduled_prompt highlight!)
  await diag.getByRole('button', { name: /最慢 Top \(2\)/ }).click()
  await diag.getByRole('button', { name: /9\.500 s/ }).click()
  await expect(detail.locator('.tr-id code')).toHaveText([remoteID])
  await expect(detail).toContainText('定时问答')
  await expect(detail).toContainText('模型上游异常')
  await expect(map.locator('[data-node="schedule"]')).toHaveAttribute('data-state', 'fail')

  // Exact Trace ID search must NOT send stale owner or window filters
  await page.getByLabel('按用户筛选').selectOption('1001')
  seenListURLs.length = 0
  await page.getByLabel('搜索完整 Trace ID').fill(remoteID)
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect.poll(() => seenListURLs.includes('?id=' + remoteID)).toBe(true)
  expect(seenListURLs.at(-1)).toBe('?id=' + remoteID)
  await expect(detail.locator('.tr-id code')).toHaveText([remoteID])
  await expect(detail.getByRole('button', { name: '复制 Trace ID' })).toHaveCount(1)

  // Switching window while in exact ID search exits search mode cleanly
  await page.getByRole('group', { name: '时间窗口' }).getByRole('button', { name: '1 小时' }).click()
  await expect(page.getByLabel('搜索完整 Trace ID')).toHaveValue('')

  // Check 360px mobile layout has zero horizontal overflow with full dashboard rendered
  await page.setViewportSize({ width: 360, height: 800 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360)
})

test('metrics API 503 degrades gracefully and legacy traces render dashes for missing fields', async ({ page }) => {
  const legacyID = 'f'.repeat(32)
  const legacyRow = {
    trace_id: legacyID, start: '2026-12-10T12:30:15Z', duration_us: 900000, status: 200,
    spans: [{ stage: 'ollama.chat', offset_us: 1000, duration_us: 850000, ok: true }],
  }
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => r.fulfill({ status: 503, json: { error: 'Service Unavailable' } }))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({ json: [legacyRow] }))

  await page.goto('/trace')
  await expect(page.locator('.tr-degraded')).toContainText('全窗口聚合接口暂不可用')
  await expect(page.getByLabel('当前列表统计')).toContainText('100.0%')
  const detail = page.getByLabel('链路详情')
  for (const label of ['端到端首答', '入口', '传输']) {
    const cell = detail.locator('.tr-summary > div', { hasText: label })
    await expect(cell.locator('strong')).toHaveText('—')
  }
})

test('empty metrics window with all-null quantiles renders dashes and empty states cleanly', async ({ page }) => {
  const pageErrors = []
  page.on('pageerror', err => pageErrors.push(err))
  const emptyMetrics = {
    meta: {
      window: '24h', from: '2026-12-09T12:00:00Z', to: '2026-12-10T12:00:00Z',
      generated_at: '2026-12-10T12:00:00Z', bucket_seconds: 3600,
      sample_count: 0, malformed_lines: 0, incomplete_count: 0,
    },
    overview: {
      total: 0, completed: 0, ok: 0, errors: 0, error_rate: 0, incomplete: 0, stream_errors: 0,
      duration_us: { p50: null, p95: null, p99: null, max: null, avg: null, count: 0 },
      first_answer_us: { p50: null, p95: null, p99: null, max: null, count: 0, coverage: 0 },
      model_ttft_us: { p50: null, p95: null, p99: null, max: null, count: 0, coverage: 0 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: {
        input: 0, output: 0, total: 0, actual_calls: 0, estimated_calls: 0,
        cost_cny: null, cost_complete: false, effective_output_tok_per_s: null,
      },
    },
    buckets: [],
    breakdowns: {
      errors: [],
      stages: [],
      tiers: [],
      relay_hops: [
        { hop: 'link', calls: 0, error_count: 0, error_rate: 0, p95_duration_us: null, top_codes: [] },
        { hop: 'relay', calls: 0, error_count: 0, error_rate: 0, p95_duration_us: null, top_codes: [] },
        { hop: 'ollama', calls: 0, error_count: 0, error_rate: 0, p95_duration_us: null, top_codes: [] },
      ],
      entries: [],
    },
    slowest: [],
    recent_errors: [],
  }

  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => r.fulfill({ json: emptyMetrics }))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({ json: [] }))

  await page.goto('/trace')
  const kpis = page.getByLabel('全窗口监控总览')
  await expect(kpis.locator('.tr-kpi').nth(0).locator('strong')).toHaveText('—')
  await expect(kpis.locator('.tr-kpi').nth(1).locator('strong')).toHaveText('—')
  await expect(kpis.locator('.tr-kpi').nth(2).locator('strong')).toHaveText('—')
  await expect(kpis).toContainText('实测吞吐 —')
  const diag = page.getByLabel('诊断拆解')
  await expect(diag).toContainText('当前窗口无异常记录')
  await expect(diag).toContainText('暂无阶段耗时样本')
  await expect(diag).toContainText('暂无已完成请求')
  expect(pageErrors).toEqual([])
})

test('1440px SVG bar center clicks align 1:1 with buckets across first, middle and last bars', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  const buckets = Array.from({ length: 12 }, (_, i) => {
    const pad = n => String(n).padStart(2, '0')
    return {
      start: `2026-12-10T${pad(i)}:00:00Z`,
      end: `2026-12-10T${pad(i + 1)}:00:00Z`,
      total: 4 + (i % 5) * 3,
      errors: i % 4 === 0 ? 1 : 0,
      error_rate: i % 4 === 0 ? 0.1 : 0,
      p95_duration_us: 400000 + i * 50000,
      p95_first_answer_us: 150000,
      p95_ttft_us: 110000,
      fallback_count: 0,
      budget_count: 0,
    }
  })
  const metrics = {
    meta: {
      window: '24h', from: buckets[0].start, to: buckets[11].end,
      generated_at: buckets[11].end, bucket_seconds: 3600,
      sample_count: 80, malformed_lines: 0, incomplete_count: 0,
    },
    overview: {
      total: 80, completed: 80, ok: 77, errors: 3, error_rate: 3 / 80, incomplete: 0, stream_errors: 0,
      duration_us: { p50: 500000, p95: 900000, p99: 950000, max: 950000, avg: 520000, count: 80 },
      first_answer_us: { p50: 140000, p95: 150000, p99: 150000, max: 150000, count: 80, coverage: 1 },
      model_ttft_us: { p50: 100000, p95: 110000, p99: 110000, max: 110000, count: 80, coverage: 1 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: { input: 2000, output: 1000, total: 3000, actual_calls: 80, estimated_calls: 0, cost_cny: null, cost_complete: false, effective_output_tok_per_s: 50 },
    },
    buckets,
    breakdowns: { errors: [], stages: [], tiers: [], relay_hops: [], entries: [] },
    slowest: [],
    recent_errors: [],
  }
  const seenListURLs = []
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => r.fulfill({ json: metrics }))
  await page.route(/\/v1\/traces(\?|$)/, r => {
    seenListURLs.push(new URL(r.request().url()).searchParams)
    r.fulfill({ json: [sample] })
  })

  await page.goto('/trace')
  for (const idx of [0, 5, 11]) {
    const target = buckets[idx]
    const bar = page.locator(`[data-bar-bucket="${target.start}"]`)
    await expect(bar).toBeVisible()
    const box = await bar.boundingBox()
    expect(box).not.toBeNull()
    seenListURLs.length = 0
    await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2)
    await expect.poll(() => seenListURLs.some(p => p.get('from') === target.start && p.get('to') === target.end)).toBe(true)
    const pad = n => String(n).padStart(2, '0')
    await expect(page.getByLabel('当前下钻筛选')).toContainText(`${pad(idx)}:00–${pad(idx + 1)}:00 UTC`)
  }
})

test('stale metrics during window switch cannot lock old buckets, missing direct trace shows empty state, and 39-char login fits 360px', async ({ page }) => {
  const longLogin = 'W'.repeat(39)
  const traceA = { ...sample, trace_id: 'a'.repeat(32), owner: 1001, entry: 'chat', stream: 'sse' }
  const traceB = { ...sample, trace_id: 'b'.repeat(32), owner: 1002, entry: 'chat', stream: 'json' }
  const missingID = 'e'.repeat(32)
  const oldBucket = { start: '2026-12-09T00:00:00Z', end: '2026-12-09T01:00:00Z', total: 6, errors: 1, error_rate: 1 / 6, p95_duration_us: 800000, p95_first_answer_us: 200000, p95_ttft_us: 150000, fallback_count: 0, budget_count: 0 }
  const newBucket = { start: '2026-12-10T11:55:00Z', end: '2026-12-10T12:00:00Z', total: 3, errors: 0, error_rate: 0, p95_duration_us: 300000, p95_first_answer_us: 100000, p95_ttft_us: 80000, fallback_count: 0, budget_count: 0 }
  const makeMetrics = (win, bucket) => ({
    meta: {
      window: win, from: bucket.start, to: bucket.end, generated_at: bucket.end,
      bucket_seconds: win === '1h' ? 300 : 3600, sample_count: bucket.total, malformed_lines: 0, incomplete_count: 0,
    },
    overview: {
      total: bucket.total, completed: bucket.total, ok: bucket.total - bucket.errors, errors: bucket.errors,
      error_rate: bucket.error_rate, incomplete: 0, stream_errors: 0,
      duration_us: { p50: 400000, p95: bucket.p95_duration_us, p99: bucket.p95_duration_us, max: bucket.p95_duration_us, avg: 400000, count: bucket.total },
      first_answer_us: { p50: 100000, p95: bucket.p95_first_answer_us, p99: bucket.p95_first_answer_us, max: bucket.p95_first_answer_us, count: bucket.total, coverage: 1 },
      model_ttft_us: { p50: 80000, p95: bucket.p95_ttft_us, p99: bucket.p95_ttft_us, max: bucket.p95_ttft_us, count: bucket.total, coverage: 1 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: { input: 500, output: 300, total: 800, actual_calls: 3, estimated_calls: 0, cost_cny: null, cost_complete: false, effective_output_tok_per_s: 40 },
    },
    buckets: [bucket],
    breakdowns: { errors: [], stages: [], tiers: [], relay_hops: [], entries: [] },
    slowest: [
      { trace_id: missingID, start: '2026-12-10T09:00:00Z', entry: 'chat', status: 502, error_kind: 'upstream', duration_us: 8800000, slowest_stage: 'ollama.chat' },
    ],
    recent_errors: [],
  })

  let release1h
  const gate1h = new Promise(resolve => { release1h = resolve })
  const seenListSearches = []
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({
    json: [{ id: 1001, login: longLogin, traces: 12 }, { id: 1002, login: 'short', traces: 2 }],
  }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, async r => {
    const u = new URL(r.request().url())
    const win = u.searchParams.get('window') || '24h'
    if (win === '1h') {
      await gate1h
      await r.fulfill({ json: makeMetrics('1h', newBucket) })
      return
    }
    await r.fulfill({ json: makeMetrics(win, oldBucket) })
  })
  await page.route(/\/v1\/traces(\?|$)/, r => {
    const u = new URL(r.request().url())
    seenListSearches.push(u.search)
    if (u.searchParams.get('id') === missingID) {
      r.fulfill({ json: [] })
      return
    }
    if (u.searchParams.get('owner') === '1002') {
      r.fulfill({ json: [traceB] })
      return
    }
    r.fulfill({ json: [traceA, traceB] })
  })

  await page.goto('/trace')
  await expect(page.getByLabel('链路详情').locator('.tr-id code')).toHaveText([traceA.trace_id])

  // (a) Clicking a Top trace whose /v1/traces?id=B returns [] must show empty state, never silently render traceA.
  await page.getByLabel('诊断拆解').getByRole('button', { name: /8\.800 s/ }).click()
  await expect(page.getByText('近 7 天未找到该链路记录。')).toBeVisible()
  await expect(page.getByLabel('链路详情')).toHaveCount(0)

  // (b) Switching owner cleans unrelated old ?id= and syncs URL & detail.
  await page.getByLabel('按用户筛选').selectOption('1002')
  await expect(page.getByLabel('链路详情').locator('.tr-id code')).toHaveText([traceB.trace_id])
  expect(new URL(page.url()).searchParams.get('id')).toBeNull()

  // (c) Stale metrics isolation during window switch (24h -> 1h with delayed response):
  // clicking the old 24h bucket while 1h metrics are pending must NOT lock the old bucket.
  seenListSearches.length = 0
  await page.getByRole('group', { name: '时间窗口' }).getByRole('button', { name: '1 小时' }).click()
  await expect(page.getByLabel('全窗口可观测面板')).toHaveAttribute('aria-busy', 'true')
  await page.locator(`[data-bucket-start="${oldBucket.start}"]`).click({ force: true })
  await expect(page.getByLabel('当前下钻筛选')).toHaveCount(0)
  expect(seenListSearches.some(s => s.includes('2026-12-09'))).toBe(false)
  release1h()
  await expect(page.locator(`[data-bucket-start="${newBucket.start}"]`)).toBeVisible()
  await expect(page.getByLabel('当前下钻筛选')).toHaveCount(0)

  // (d) 360px mobile viewport with 39-char GitHub login has zero horizontal overflow.
  await page.getByLabel('按用户筛选').selectOption('1001')
  await page.setViewportSize({ width: 360, height: 800 })
  await expect(page.getByLabel('链路详情')).toContainText('@' + longLogin)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

test('24h->1h->24h bounce and refresh stay stale until latest metrics arrive, and obsolete bucket clears', async ({ page }) => {
  const bOld24h = { start: '2026-12-09T00:00:00Z', end: '2026-12-09T01:00:00Z', total: 5, errors: 0, error_rate: 0, p95_duration_us: 400000, p95_first_answer_us: 120000, p95_ttft_us: 90000, fallback_count: 0, budget_count: 0 }
  const bNew24h = { start: '2026-12-10T10:00:00Z', end: '2026-12-10T11:00:00Z', total: 8, errors: 1, error_rate: 0.125, p95_duration_us: 700000, p95_first_answer_us: 160000, p95_ttft_us: 110000, fallback_count: 0, budget_count: 0 }
  const bRefresh24h = { start: '2026-12-10T11:00:00Z', end: '2026-12-10T12:00:00Z', total: 4, errors: 0, error_rate: 0, p95_duration_us: 300000, p95_first_answer_us: 100000, p95_ttft_us: 80000, fallback_count: 0, budget_count: 0 }
  const makeMetrics = (win, bucket) => ({
    meta: { window: win, from: bucket.start, to: bucket.end, generated_at: bucket.end, bucket_seconds: 3600, sample_count: bucket.total, malformed_lines: 0, incomplete_count: 0 },
    overview: {
      total: bucket.total, completed: bucket.total, ok: bucket.total - bucket.errors, errors: bucket.errors,
      error_rate: bucket.error_rate, incomplete: 0, stream_errors: 0,
      duration_us: { p50: 300000, p95: bucket.p95_duration_us, p99: bucket.p95_duration_us, max: bucket.p95_duration_us, avg: 300000, count: bucket.total },
      first_answer_us: { p50: 100000, p95: bucket.p95_first_answer_us, p99: bucket.p95_first_answer_us, max: bucket.p95_first_answer_us, count: bucket.total, coverage: 1 },
      model_ttft_us: { p50: 80000, p95: bucket.p95_ttft_us, p99: bucket.p95_ttft_us, max: bucket.p95_ttft_us, count: bucket.total, coverage: 1 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: { input: 200, output: 100, total: 300, actual_calls: bucket.total, estimated_calls: 0, cost_cny: null, cost_complete: false, effective_output_tok_per_s: 35 },
    },
    buckets: [bucket],
    breakdowns: { errors: [], stages: [], tiers: [], relay_hops: [], entries: [] },
    slowest: [],
    recent_errors: [],
  })

  let count24h = 0
  let releaseSecond24h
  const gateSecond24h = new Promise(resolve => { releaseSecond24h = resolve })
  let releaseRefresh24h
  const gateRefresh24h = new Promise(resolve => { releaseRefresh24h = resolve })
  const seenListSearches = []

  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, async r => {
    const win = new URL(r.request().url()).searchParams.get('window') || '24h'
    if (win === '1h') {
      // Never resolves before the user bounces back to 24h.
      await new Promise(() => {})
    }
    count24h += 1
    if (count24h === 1) {
      await r.fulfill({ json: makeMetrics('24h', bOld24h) })
      return
    }
    if (count24h === 2) {
      await gateSecond24h
      await r.fulfill({ json: makeMetrics('24h', bNew24h) })
      return
    }
    await gateRefresh24h
    await r.fulfill({ json: makeMetrics('24h', bRefresh24h) })
  })
  await page.route(/\/v1\/traces(\?|$)/, r => {
    seenListSearches.push(new URL(r.request().url()).search)
    r.fulfill({ json: [sample] })
  })

  await page.goto('/trace')
  await expect(page.locator(`[data-bucket-start="${bOld24h.start}"]`)).toBeVisible()
  await expect(page.getByLabel('全窗口可观测面板')).not.toHaveAttribute('aria-busy', 'true')

  // Bounce 24h -> 1h -> 24h before new 24h arrives: old 24h chart must stay stale/unclickable.
  seenListSearches.length = 0
  await page.getByRole('group', { name: '时间窗口' }).getByRole('button', { name: '1 小时' }).click()
  await page.getByRole('group', { name: '时间窗口' }).getByRole('button', { name: '24 小时' }).click()
  await expect(page.getByLabel('全窗口可观测面板')).toHaveAttribute('aria-busy', 'true')
  await page.locator(`[data-bucket-start="${bOld24h.start}"]`).click({ force: true })
  await expect(page.getByLabel('当前下钻筛选')).toHaveCount(0)
  expect(seenListSearches.some(s => s.includes('2026-12-09'))).toBe(false)

  // Release fresh 24h metrics -> new bucket becomes active and clickable.
  releaseSecond24h()
  await expect(page.locator(`[data-bucket-start="${bNew24h.start}"]`)).toBeVisible()
  await expect(page.getByLabel('全窗口可观测面板')).not.toHaveAttribute('aria-busy', 'true')
  await page.locator(`[data-bucket-start="${bNew24h.start}"]`).click()
  await expect(page.getByLabel('当前下钻筛选')).toContainText('10:00–11:00 UTC')

  // Manual refresh: stays stale while in flight, then auto-clears obsolete bucket not in new buckets.
  await page.getByRole('button', { name: '刷新' }).click()
  await expect(page.getByLabel('全窗口可观测面板')).toHaveAttribute('aria-busy', 'true')
  releaseRefresh24h()
  await expect(page.locator(`[data-bucket-start="${bRefresh24h.start}"]`)).toBeVisible()
  await expect(page.getByLabel('全窗口可观测面板')).not.toHaveAttribute('aria-busy', 'true')
  await expect(page.getByLabel('当前下钻筛选')).toHaveCount(0)
})

test('clicking a Top trace stays pinned across an in-flight bucket list response and preserves URL id', async ({ page }) => {
  const traceA = { ...sample, trace_id: 'a'.repeat(32), start: '2026-12-10T10:10:00Z', duration_us: 1200000, owner: 1001, entry: 'chat', stream: 'sse' }
  const traceB = { ...sample, trace_id: 'b'.repeat(32), start: '2026-12-10T11:10:00Z', duration_us: 7700000, owner: 1002, entry: 'chat', stream: 'json' }
  const bucketA = { start: '2026-12-10T10:00:00Z', end: '2026-12-10T11:00:00Z', total: 1, errors: 0, error_rate: 0, p95_duration_us: 1200000, p95_first_answer_us: 200000, p95_ttft_us: 150000, fallback_count: 0, budget_count: 0 }
  const metrics = {
    meta: { window: '24h', from: bucketA.start, to: bucketA.end, generated_at: bucketA.end, bucket_seconds: 3600, sample_count: 2, malformed_lines: 0, incomplete_count: 0 },
    overview: {
      total: 2, completed: 2, ok: 2, errors: 0, error_rate: 0, incomplete: 0, stream_errors: 0,
      duration_us: { p50: 1200000, p95: 7700000, p99: 7700000, max: 7700000, avg: 4450000, count: 2 },
      first_answer_us: { p50: 200000, p95: 200000, p99: 200000, max: 200000, count: 1, coverage: 0.5 },
      model_ttft_us: { p50: 150000, p95: 150000, p99: 150000, max: 150000, count: 1, coverage: 0.5 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: { input: 100, output: 50, total: 150, actual_calls: 2, estimated_calls: 0, cost_cny: null, cost_complete: false, effective_output_tok_per_s: 30 },
    },
    buckets: [bucketA],
    breakdowns: { errors: [], stages: [], tiers: [], relay_hops: [], entries: [] },
    slowest: [
      { trace_id: traceB.trace_id, start: traceB.start, entry: 'chat', status: 200, duration_us: 7700000, slowest_stage: 'ollama.chat' },
    ],
    recent_errors: [],
  }

  let releaseBucketList
  const gateBucketList = new Promise(resolve => { releaseBucketList = resolve })

  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => r.fulfill({ json: metrics }))
  await page.route(/\/v1\/traces(\?|$)/, async r => {
    const u = new URL(r.request().url())
    if (u.searchParams.get('from') === bucketA.start) {
      await gateBucketList
      await r.fulfill({ json: [traceA] })
      return
    }
    await r.fulfill({ json: [traceA, traceB] })
  })

  await page.goto('/trace')
  await expect(page.locator('.tr-list button')).toHaveCount(2)

  // Click bucketA (holds list request), then immediately click Top traceB while B is still in old list.
  await page.locator(`[data-bucket-start="${bucketA.start}"]`).click()
  await page.getByLabel('诊断拆解').getByRole('button', { name: /7\.700 s/ }).click()
  const detail = page.getByLabel('链路详情')
  await expect(detail.locator('.tr-id code')).toHaveText([traceB.trace_id])
  expect(new URL(page.url()).searchParams.get('id')).toBe(traceB.trace_id)

  // Release bucket list response containing only traceA: detail must stay pinned to B and URL must keep ?id=B.
  releaseBucketList()
  await expect(page.locator('.tr-list button')).toHaveCount(1)
  await expect(page.getByTitle(traceA.trace_id)).toBeVisible()
  await expect(detail.locator('.tr-id code')).toHaveText([traceB.trace_id])
  expect(new URL(page.url()).searchParams.get('id')).toBe(traceB.trace_id)

  // User explicitly clicks traceA in list -> switches cleanly and updates URL; clearing drill-down clears URL id.
  await page.getByTitle(traceA.trace_id).click()
  await expect(detail.locator('.tr-id code')).toHaveText([traceA.trace_id])
  expect(new URL(page.url()).searchParams.get('id')).toBe(traceA.trace_id)
  await page.getByRole('button', { name: '清除全部' }).click()
  expect(new URL(page.url()).searchParams.get('id')).toBeNull()
})

test('Ollama breakdown timings and decode throughput render cleanly and fall back to dashes for legacy traces at 360px', async ({ page }) => {
  const withBreakdown = {
    ...sample,
    trace_id: '1'.repeat(32),
    entry: 'chat',
    stream: 'sse',
    model_calls: [{
      tier: 'primary', reason: 'context', offset_us: 1000, duration_us: 1600000, ttft_us: 520000,
      load_us: 120000, prompt_eval_us: 380000, eval_us: 1000000,
      input_tokens: 200, output_tokens: 55, estimated: false, ok: true,
    }],
  }
  const legacyCall = {
    ...sample,
    trace_id: '2'.repeat(32),
    entry: 'chat',
    stream: 'sse',
    model_calls: [{
      tier: 'primary', reason: 'context', offset_us: 1000, duration_us: 900000,
      input_tokens: 100, output_tokens: 30, estimated: false, ok: true,
    }],
  }
  const metrics = {
    meta: {
      window: '24h', from: '2026-12-09T12:00:00Z', to: '2026-12-10T12:00:00Z',
      generated_at: '2026-12-10T12:00:00Z', bucket_seconds: 3600,
      sample_count: 2, malformed_lines: 0, incomplete_count: 0,
    },
    overview: {
      total: 2, completed: 2, ok: 2, errors: 0, error_rate: 0, incomplete: 0, stream_errors: 0,
      duration_us: { p50: 900000, p95: 1600000, p99: 1600000, max: 1600000, avg: 1250000, count: 2 },
      first_answer_us: { p50: null, p95: null, p99: null, max: null, count: 0, coverage: 0 },
      model_ttft_us: { p50: 520000, p95: 520000, p99: 520000, max: 520000, count: 1, coverage: 0.5 },
      fallback_count: 0, fallback_rate: 0, budget_blocked_count: 0, policy_denied_count: 0,
      tokens: {
        input: 300, output: 85, total: 385, actual_calls: 2, estimated_calls: 0,
        cost_cny: null, cost_complete: false, effective_output_tok_per_s: 34.0, decode_tok_per_s: 55.0,
      },
    },
    buckets: [],
    breakdowns: { errors: [], stages: [], tiers: [], relay_hops: [], entries: [] },
    slowest: [],
    recent_errors: [],
  }
  await page.route('**/v1/session', r => r.fulfill({ json: { session_id: 'operator', operator: true } }))
  await page.route(/\/v1\/traces\/owners(\?|$)/, r => r.fulfill({ json: [] }))
  await page.route(/\/v1\/traces\/metrics(\?|$)/, r => r.fulfill({ json: metrics }))
  await page.route(/\/v1\/traces(\?|$)/, r => r.fulfill({ json: [withBreakdown, legacyCall] }))

  await page.goto('/trace')
  const kpis = page.getByLabel('全窗口监控总览')
  await expect(kpis).toContainText('解码吞吐 55.0 tok/s')

  const calls = page.getByLabel('模型调用明细')
  await expect(calls).toContainText('冷加载 120.00 ms')
  await expect(calls).toContainText('Prefill 380.00 ms')
  await expect(calls).toContainText('解码 1.000 s')
  await expect(calls).toContainText('解码吞吐 55.0 tok/s')

  // Historical trace missing Ollama breakdown renders dashes.
  await page.getByTitle(legacyCall.trace_id).click()
  await expect(calls).toContainText('冷加载 — · Prefill — · 解码 — · 解码吞吐 —')

  // Verify 360px mobile viewport has zero horizontal overflow.
  await page.setViewportSize({ width: 360, height: 800 })
  await page.getByTitle(withBreakdown.trace_id).click()
  await expect(calls).toContainText('冷加载 120.00 ms')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360)
})
