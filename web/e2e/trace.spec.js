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
  { ...sample, trace_id: 'b'.repeat(32), status: 429, model_calls: [{ ...call, failure: 'budget', input_tokens: 0 }] },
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
  await expect(node('web')).toHaveAttribute('data-state','hit')
  for (const key of ['notes','memory','cli','wechat','planner','executor','email','calendar','github','files','events']) {
    await expect(node(key)).toHaveAttribute('data-state','idle')
  }
  await node('router').click()
  await expect(page.getByLabel('节点详情', {exact:true})).toContainText('主模型 · 回退')
  await expect(page.getByLabel('节点详情', {exact:true})).toContainText('78 Token')
  for (const width of [1440, 1024, 820, 768, 390, 360, 320]) {
    await page.setViewportSize({width, height:900})
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
    expect(await map.locator('button').evaluateAll(nodes => nodes.filter(n => n.scrollWidth>n.clientWidth+1).map(n=>n.dataset.node))).toEqual([])
  }
  await page.getByRole('button',{name:'执行时间线'}).click()
  await expect(page.getByText('ollama.chat',{exact:true})).toBeVisible()
  await page.getByRole('button',{name:'架构图'}).click()
  await page.getByTitle(denied.trace_id).click()
  await expect(node('identity')).toHaveAttribute('data-state','fail')
  await expect(node('router')).toHaveAttribute('data-state','idle')
  await expect(usage).toContainText('无用量记录')
  await page.getByTitle(rows[1].trace_id).click()
  await expect(usage).toContainText('0 Token')
  await page.getByTitle(rows[3].trace_id).click()
  await expect(usage).toContainText('无用量记录')
  await expect(page.getByText(/暂时只有开始记录/)).toBeVisible()
})
