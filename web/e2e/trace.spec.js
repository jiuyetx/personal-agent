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
  await page.route('**/v1/traces', r => r.fulfill({ json: rows }))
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
  await page.route('**/v1/traces', r => r.fulfill({ json: rows }))
  await page.route('**/v1/traces/owners', r => r.fulfill({ json: [] }))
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
  await page.route('**/v1/traces', r => r.fulfill({json:[success,denied,...rows.slice(1)]}))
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
  await page.route('**/v1/traces', r => r.fulfill({json:[device,remember,failure]}))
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
  await page.route('**/v1/traces', r => r.fulfill({json:[failure,pending,denied,rows[2]]}))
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
  await page.route('**/v1/traces', r => r.fulfill({json:[fallback,failure,closed,rows[2]]}))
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
