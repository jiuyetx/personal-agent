import { expect, test } from '@playwright/test'

const id = 'a'.repeat(32)
const meta = { trace_id:'b'.repeat(32), conversation_id:id }
const frame = (event, data) => 'event: ' + event + '\ndata: ' + JSON.stringify(data) + '\n\n'
const sessionA = { session_id:'session-a', operator:true }
const turnItem = (revision, question, answer, extra = {}) => ({
  kind:'turn', target:id, at:Date.now() * 1000,
  turn:{revision, question, answer, ...extra},
})

async function mockChat(context) {
  const state = { session:sessionA, items:[], action:null, failed:false }
  const page = (params, items, revision) => ({
    conversation_id:id, revision:revision ?? items.length, more:false,
    items: params.get('after') ? [] : items,
  })
  await context.route('**/v1/**', async route => {
    const req = route.request()
    const url = new URL(req.url())
    const path = url.pathname
    if (!state.session) return route.fulfill({status:401})
    if (path === '/v1/session') return route.fulfill({json:state.session})
    if (req.headers()['x-webchat-session'] !== state.session.session_id) return route.fulfill({status:401})
    if (path === '/v1/conversations') {
      return route.fulfill({json: state.items.some(i => i.turn) ? [{
        conversation_id:id, title:state.items.find(i => i.turn)?.turn.question,
        updated_at:new Date().toISOString(), revision:state.items.length,
      }] : []})
    }
    if (path === '/v1/timeline' && req.method() === 'GET') {
      return route.fulfill({json:page(url.searchParams, state.items)})
    }
    if (path === '/v1/timeline' && req.method() === 'POST') {
      const {revision} = req.postDataJSON()
      for (const item of state.items) {
        if (item.turn?.revision === revision) item.turn.suggestions_dismissed = true
      }
      return route.fulfill({json:{}})
    }
    if (path === '/v1/followups' && req.method() === 'POST') {
      const {event} = req.postDataJSON()
      for (const item of state.items) {
        if (item.kind === 'followup' && item.target === event) item.followup.selected = -1
      }
      return route.fulfill({json:{}})
    }
    if (path.startsWith('/v1/actions/')) {
      if (req.method() === 'GET') return route.fulfill({json:state.action})
      const {action, force} = req.postDataJSON()
      state.action = {...state.action, status: action === 'approve' ? 'executed' : 'cancelled',
        receipt:{ok:action === 'approve', detail: force ? 'forced' : ''}}
      return route.fulfill({json:state.action})
    }
    if (path !== '/v1/chat') return route.fulfill({status:404})
    const { message, timeline, autonomy, choice, followup } = req.postDataJSON()
    expect(timeline).toBe(true)
    if (state.session.work_updates) expect(autonomy).toBe(true)
    expect(req.headers().accept).toBe('text/event-stream')
    if (message === 'stop') {
      await new Promise(resolve => setTimeout(resolve, 1000))
      return route.fulfill({status:504})
    }
    if (message === 'fail' && !state.failed) {
      state.failed = true
      return route.fulfill({status:502})
    }
    const answer = '测试回答，<img src=x onerror=alert(1)>。'
    const revision = state.items.filter(i => i.turn).length + 1
    const suggestions = revision === 1 ? state.options : undefined
    if (followup) {
      for (const item of state.items) {
        if (item.kind === 'followup' && item.target === followup.id) item.followup.selected = followup.option
      }
    }
    const recorded = choice ?? undefined
    state.items.push(turnItem(revision, message, answer, {suggestions, choice: recorded}))
    return route.fulfill({
      contentType:'text/event-stream',
      body:frame('meta',meta) + frame('delta',{text:answer}) + frame('done',{...meta,revision,suggestions,choice:recorded}),
    })
  })
  await context.route('**/auth/logout', route => {
    state.session = null
    return route.fulfill({status:204})
  })
  return state
}

async function send(page, text) {
  await page.getByRole('textbox').fill(text)
  await page.getByLabel('发送消息').click()
}

test('one session merges history, sends, resumes and retries', async ({ context, page }) => {
  const state = await mockChat(context)
  state.items = [
    turnItem(1, '旧会话的问题', '旧会话的回答'),
    turnItem(2, '第二轮', '第二个回答'),
  ]
  await page.goto('/chat')
  await expect(page.getByText('旧会话的问题')).toBeVisible()
  await expect(page.getByText('旧会话的回答')).toBeVisible()
  await send(page, '你好')
  await expect(page.getByText(/测试回答，<img/)).toBeVisible()
  await expect(page.getByText('查看链路')).toHaveAttribute('href', '/trace?id=' + meta.trace_id)
  await page.reload()
  await expect(page.getByText('你好')).toBeVisible()
  await expect(page.getByText(/测试回答/)).toHaveCount(1)
  await send(page, 'stop')
  await page.getByLabel('停止生成').click()
  await expect(page.getByText('已停止生成')).toBeVisible()
  await send(page, 'fail')
  await expect(page.getByText('暂时无法连接模型，请稍后重试。')).toBeVisible()
  await page.getByText('重新发送').click()
  await expect(page.getByText(/测试回答/)).toHaveCount(2)
})

test('switching accounts clears the transcript', async ({ context, page }) => {
  const state = await mockChat(context)
  await page.goto('/chat')
  await send(page, 'A-only')
  await expect(page.getByText(/测试回答/)).toBeVisible()
  await page.getByRole('textbox').fill('private unsent draft')
  state.session = { session_id:'session-b', operator:false }
  state.items = []
  const second = await context.newPage()
  await second.goto('/')
  await expect(page.getByText('请求链路')).toHaveCount(0)
  await expect(page.getByText('A-only')).toHaveCount(0)
  await expect(page.getByRole('textbox')).toHaveValue('')
  await expect(page.locator('header')).not.toContainText('请求链路')
  await second.getByRole('button', {name:'退出登录'}).click()
  for (const tab of [page, second]) await expect(tab.getByText('使用 GitHub 登录')).toBeVisible()
})

test('mobile layout keeps the single column usable', async ({ context, page }) => {
  const state = await mockChat(context)
  state.session = {session_id:'mobile', operator:false}
  state.items = [turnItem(1, '手机问题', '手机回答')]
  await page.setViewportSize({width:390, height:844})
  await page.goto('/chat')
  await expect(page.getByText('手机回答')).toBeVisible()
  await send(page, '继续')
  await expect(page.getByText(/测试回答/)).toBeVisible()
  await expect(page.getByText('请求链路')).toHaveCount(0)
  expect(await page.evaluate(() => document.body.scrollWidth)).toBeLessThanOrEqual(390)
})

test('work results and follow-up choices arrive inside the same timeline', async ({ context, page }) => {
  const state = await mockChat(context)
  state.session = {...sessionA, work_updates: true}
  state.items = [
    turnItem(1, '请在后台帮我整理面试清单', '好的，已在后台开始。'),
    {kind:'followup', target:'f1', at:Date.now() * 1000, followup:{
      title:'已完成 · 面试清单', detail:'第一项 <img src=x>', target_kind:'workflow',
      target:id, outcome:'completed', options:[{label:'基于清单继续准备'},{label:'先放着'}],
    }},
  ]
  await page.goto('/chat')
  await expect(page.getByText('第一项 <img src=x>')).toBeVisible()
  const card = page.locator('.pa-followup')
  await expect(card.locator('img')).toHaveCount(0)
  await card.getByRole('button', {name:'基于清单继续准备'}).click()
  await expect(page.locator('.pa-question').last()).toHaveText('基于清单继续准备')
  await expect(card.getByRole('button', {name:'基于清单继续准备'})).toHaveAttribute('aria-pressed','true')
})

test('workflow and pending action cards open their dialogs', async ({ context, page }) => {
  const state = await mockChat(context)
  state.items = [
    turnItem(1, '跑一个工作流', '已安排。'),
    {kind:'workflow', target:id, at:Date.now() * 1000, title:'面试准备', state:'completed'},
    {kind:'action', target:'d'.repeat(32), at:Date.now() * 1000, title:'发送邮件给团队', state:'pending'},
  ]
  state.action = {id:'d'.repeat(32), kind:'gmail.send', status:'pending', summary:'发送邮件给团队',
    source:'chat', created_at:Math.floor(Date.now()/1000),
    preview:{account:'me@example.com', to:'team@example.com', subject:'周报'}}
  await page.route('**/v1/workflows', route => route.fulfill({json:[]}))
  await page.route('**/v1/workflows/**', route => route.fulfill({json:{
    id, kind:'web_brief', status:'completed', title:'面试准备',
    steps:[], artifacts:[], usage:{calls:0, tokens:0, estimated:false},
  }}))
  await page.goto('/chat')
  await page.getByText('面试准备').click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await page.getByText('发送邮件给团队').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByText('team@example.com')).toBeVisible()
  await dialog.getByRole('button', {name:'批准执行'}).click()
  await expect(dialog.getByText('已执行')).toBeVisible()
})

test('tap a proposed reply once, keep the draft and show the decision in history', async ({ context, page }) => {
  const state = await mockChat(context)
  state.session = {...sessionA, work_updates:true}
  const first = '我从 App 发，你帮我准备文案'
  const second = '先按原来的方式，帮我准备网页版文案'
  state.options = [{kind:'decision', title:first}, {kind:'decision', title:second}]
  await page.setViewportSize({width:390, height:844})
  await page.goto('/chat')
  await send(page, '我怎么选？')
  const replies = page.getByRole('group', {name:'建议回复'})
  const options = replies.locator('button[aria-pressed]')
  await expect(options).toHaveCount(2)
  await page.getByRole('textbox').fill('我的草稿')
  await options.filter({hasText:second}).click()
  await expect(page.locator('.pa-question').last()).toHaveText(second)
  await expect(page.getByRole('textbox')).toHaveValue('我的草稿')
  await expect(page.getByLabel('停止生成')).toHaveCount(0)
  expect(state.items.filter(i => i.turn)).toHaveLength(2)
  expect(state.items[1].turn.choice).toEqual({revision:1, options:[2]})
  await page.reload()
  await expect(replies.getByRole('button', {name:second})).toHaveAttribute('aria-pressed','true')
  await expect(replies.getByRole('button', {name:first})).toBeDisabled()
})

test('a pending answer shows live steps only until text, cancellation or failure', async ({ context, page }) => {
  await mockChat(context)
  await page.setViewportSize({width:390, height:844})
  await page.clock.install()
  // Keep the synthetic body open. Each push happens after asserting what the
  // browser has actually rendered from all preceding bytes.
  await page.addInitScript(() => {
    const fetch = window.fetch
    window.fetch = (path, init) => {
      if (path !== '/v1/chat') return fetch(path, init)
      const body = new ReadableStream({
        start(controller) {
          window.pushFrame = frame => controller.enqueue(new TextEncoder().encode(frame))
          init.signal.addEventListener('abort', () => controller.error(init.signal.reason))
        },
      })
      return Promise.resolve(new Response(body, {headers:{'Content-Type':'text/event-stream'}}))
    }
    const timers = new Set()
    const start = window.setInterval, stop = window.clearInterval
    window.waitTimers = () => timers.size
    window.setInterval = (callback, period, ...args) => {
      const id = start(callback, period, ...args)
      if (period === 1000) timers.add(id)
      return id
    }
    window.clearInterval = id => { timers.delete(id); stop(id) }
  })
  const push = (name, data) => page.evaluate(value => window.pushFrame(value), frame(name, data))
  const timerCount = () => page.evaluate(() => window.waitTimers())
  const progress = page.locator('.pa-progress')
  await page.goto('/chat')
  await expect(page.getByText('今天想聊点什么？')).toBeVisible()
  await send(page, '等待测试')
  await expect(progress).toContainText('等待回复')
  await expect.poll(timerCount).toBe(1)
  await push('meta',meta)
  await push('status',{stage:'tool', label:'secret', step:3})
  await expect(progress).not.toContainText(/已收到|已完成|secret/)
  await push('status',{stage:'received', label:'已收到，正在准备处理…', step:1})
  await expect(progress).toContainText('已收到，正在准备处理…')
  await expect(progress).not.toContainText('已完成')
  await push('status',{stage:'thinking', label:'正在思考', step:2})
  await expect(progress).toContainText('正在思考')
  await push('status',{stage:'tool', label:'正在读取邮件内容', step:3})
  await push('delta',{text:'  '})
  await expect(progress).toContainText('正在读取邮件内容')
  await expect(progress).toContainText('已完成步骤 · 接收请求、思考')
  await page.clock.runFor(17000)
  await expect(progress).toContainText(/1[67] 秒/)
  await expect(progress).toContainText('仍在处理中')
  expect(await page.evaluate(() => document.body.scrollWidth)).toBeLessThanOrEqual(390)
  await push('status',{stage:'tool', label:'正在创建定时任务', step:4})
  await push('status',{stage:'thinking', label:'正在思考', step:5})
  await expect(progress).toContainText('已完成步骤 · 思考、读取邮件内容、尝试创建定时任务')
  await page.getByLabel('停止生成').click()
  await expect(progress).toHaveCount(0)
  await expect.poll(timerCount).toBe(0)
  await page.getByText('重新发送').click()
  await expect(progress).toContainText('等待回复')
  await expect(progress).not.toContainText(/已收到|已完成|仍在处理中/)
  await push('meta',meta)
  await push('status',{stage:'thinking', label:'正在思考', step:2})
  await expect(progress).toContainText('正在思考')
  await expect(progress).not.toContainText('已完成')
  await push('error',{status:502})
  await expect(progress).toHaveCount(0)
  await expect.poll(timerCount).toBe(0)
  await page.getByText('重新发送').click()
  await expect(progress).toContainText('等待回复')
  await push('meta',meta)
  await push('delta',{text:'**首段正文**'})
  await expect(page.locator('.pa-answer strong')).toHaveText('首段正文')
  await expect(progress).toHaveCount(0)
  await expect.poll(timerCount).toBe(0)
  await push('status',{stage:'received', label:'已收到，正在准备处理…', step:1})
  await push('done',{...meta,revision:1})
  await expect(page.getByLabel('停止生成')).toHaveCount(0)
  await expect(page.locator('.pa-answer')).not.toContainText(/已收到|已完成|仍在处理中/)
})

test('an automatic interest briefing can be read with its original link', async ({ context, page }) => {
  const state = await mockChat(context)
  state.items = [turnItem(1, '个人兴趣简报 · 12-30 08:00', '【AI 工程】合成项目\n项目支持从检查点恢复智能体任务。\n原文 https://example.org/project', {automatic:true})]
  await page.goto('/chat')
  await expect(page.getByText('个人兴趣简报 · 12-30 08:00')).toBeVisible()
  await expect(page.getByText(/项目支持从检查点恢复智能体任务/)).toBeVisible()
  await expect(page.getByRole('link', {name: 'https://example.org/project'})).toHaveAttribute('href', 'https://example.org/project')
  await page.reload()
  await expect(page.getByText(/项目支持从检查点恢复智能体任务/)).toHaveCount(1)
})

test('high-frequency multi-delta SSE streaming coalesces cleanly and stays overflow-free at 360px', async ({ context, page }) => {
  await page.setViewportSize({ width: 360, height: 740 })
  await mockChat(context)
  const chunks = Array.from({ length: 40 }, (_, i) => `片段${i + 1} `)
  const full = chunks.join('')
  await context.route('**/v1/chat', route => route.fulfill({
    contentType: 'text/event-stream',
    body: frame('meta', meta) + chunks.map(text => frame('delta', { text })).join('') + frame('done', { ...meta, revision: 1 }),
  }))
  await page.goto('/chat')
  await send(page, '流式性能验证')
  await expect(page.locator('.pa-answer')).toContainText('片段1 ')
  await expect(page.locator('.pa-answer')).toContainText('片段40')
  await expect(page.locator('.pa-answer')).toContainText(full.trim())
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true)
})
