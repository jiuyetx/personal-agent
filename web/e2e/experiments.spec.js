import { expect, test } from '@playwright/test'

const id = 'd'.repeat(32)
const trace = 'e'.repeat(32)
const session = {session_id:'test-session', operator:true}
const a = {active:true, id:42, version:'ac1db73ba148', arm:'A', prompt:'default', model:'primary',
  requests:120, success:114, helpful:9, unhelpful:1, p50_us:120000, p95_us:1400000,
  first_token_p50_us:40000, stream_samples:100, input_tokens:9000, output_tokens:2400,
  calls:120, priced_calls:120, estimated_calls:0, cost_cny:1.2, fallbacks:0, blocked:0}
const b = {...a,arm:'B',prompt:'concise',model:'fast',p95_us:1050000,success:108,helpful:0,unhelpful:0,
  priced_calls:2, cost_cny:0.003, estimated_calls:60, fallbacks:6, blocked:3}

test('operator compares full-window arms without conflating missing quality or cost with zero',async ({page}) => {
  await page.route('**/v1/session', r=>r.fulfill({json:session}))
  await page.route('**/v1/traces', r=>r.fulfill({json:[{
    trace_id:trace,start:'2026-12-10T12:30:15Z',duration_us:1800000,status:200,experiment:b,spans:[],
  }]}))
  let reports = 0
  await page.route('**/v1/experiments', r=>{
    expect(r.request().headers()['x-webchat-session']).toBe(session.session_id)
    reports++
    return r.fulfill({json:[a,b,{...a,id:41,active:false,cost_cny:null,priced_calls:0}]})
  })
  await page.goto('/trace')
  await expect(page.getByText(/实验 #42 · B 组 · 精简 · 快速模型/)).toBeVisible()
  expect(reports).toBe(0)
  await page.getByRole('button',{name:'A/B 实验对比'}).click()
  const table=page.getByRole('table',{name:'A/B 实验指标'})
  const row=label=>table.getByRole('row').filter({hasText:label})
  await expect(row('好评率')).toContainText('90.0%')
  await expect(row('好评率').locator('td').last()).toContainText('—')
  await expect(row('响应 P95')).toContainText('1.400 s')
  await expect(row('响应 P95')).toContainText('-25.0%')
  await expect(row('请求成功率')).toContainText('-5.0 个百分点')
  await expect(row('好评率').locator('.ab-delta')).toHaveCount(0)
  await expect(row('平均费用').locator('.ab-delta')).toHaveCount(0)
  await expect(row('总费用')).toContainText('计价 2 / 120 次')
  await expect(row('平均费用').locator('td').last()).toContainText('—')
  await expect(row('平均费用').locator('td').first()).toContainText('¥0.010000')
  for(const width of [1280,768,390,320]){
    await page.setViewportSize({width,height:810})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
  }
  await page.getByLabel('选择实验版本').selectOption({index:1})
  await expect(table).toContainText('暂无样本')
  await expect(row('总费用')).not.toContainText('¥')
  await page.getByRole('button',{name:'刷新',exact:true}).click()
  await expect.poll(()=>reports).toBe(2)
})

test('only committed experiment replies can be rated, changed, or cleared',async ({page})=>{
  const votes=[]
  await page.route('**/v1/session',r=>r.fulfill({json:{...session,operator:false}}))
  await page.route('**/v1/conversations',r=>r.fulfill({json:[{conversation_id:id,updated_at:new Date().toISOString(),title:'历史示例',revision:2}]}))
  await page.route('**/v1/conversations/'+id,r=>r.fulfill({json:[
    {revision:1,question:'旧问题',answer:'旧回答'},
    {revision:2,question:'新问题',answer:'新回答',feedback:{rating:1}},
  ]}))
  const meta={trace_id:trace,conversation_id:id}
  const frame=(event,data)=>'event: '+event+'\ndata: '+JSON.stringify(data)+'\n\n'
  await page.route('**/v1/chat',r=>r.fulfill({contentType:'text/event-stream',
    body:frame('meta',meta)+frame('delta',{text:'测试回答'})+frame('done',{...meta,revision:1,can_rate:true})}))
  await page.route('**/v1/feedback',r=>{
    const req=r.request()
    expect(req.method()).toBe('POST')
    expect(req.headers()['x-webchat-session']).toBe(session.session_id)
    votes.push(req.postDataJSON())
    return r.fulfill({status:votes.length===4?503:204})
  })
  await page.goto('/chat')
  await page.getByRole('textbox').fill('提问')
  await page.getByLabel('发送消息').click()
  const up=page.getByRole('button',{name:'有帮助',exact:true})
  const down=page.getByRole('button',{name:'没帮助',exact:true})
  await up.click()
  await expect(up).toHaveAttribute('aria-pressed','true')
  await down.click()
  await expect(down).toHaveAttribute('aria-pressed','true')
  await down.click()
  await expect(down).toHaveAttribute('aria-pressed','false')
  expect(votes).toEqual([1,-1,0].map(rating=>({rating,conversation_id:id,revision:1})))
  await page.getByRole('button',{name:'新对话',exact:true}).click()
  await page.getByTitle('历史示例').click()
  await expect(up).toHaveCount(1)
  await expect(up).toHaveAttribute('aria-pressed','true')
  await down.click()
  await expect(page.getByText('提交失败，请重试')).toBeVisible()
  await expect(up).toHaveAttribute('aria-pressed','true')
  expect(votes.at(-1).revision).toBe(2)
})
