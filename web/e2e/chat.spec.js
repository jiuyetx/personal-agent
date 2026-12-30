import { expect, test } from '@playwright/test'

const id = 'a'.repeat(32)
const meta = { trace_id:'b'.repeat(32), conversation_id:id }
const frame = (event, data) => 'event: ' + event + '\ndata: ' + JSON.stringify(data) + '\n\n'
const sessionA = { session_id:'session-a', operator:true }

async function mockChat(context) {
  const state = { session:sessionA, history:[], failed:false }
  await context.route('**/v1/**', async route => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if (!state.session) return route.fulfill({status:401})
    if (path === '/v1/session') return route.fulfill({json:state.session})
    if (req.headers()['x-webchat-session'] !== state.session.session_id) return route.fulfill({status:401})
    if (path === '/v1/timeline' && new URL(req.url()).searchParams.get('include') === 'work') {
      return route.fulfill({json:state.deliveries || []})
    }
    if (path === '/v1/conversations') {
      return route.fulfill({json: state.history.length ? [{
        conversation_id:id, title:state.history[0].question, updated_at:'2026-12-01T12:04:03Z', revision:state.history.length,
      }] : []})
    }
    if (path === '/v1/conversations/' + id) {
      if (req.method() === 'DELETE') {
        state.history = []
        return route.fulfill({status:204})
      }
      return route.fulfill({json:state.history})
    }
    if (path !== '/v1/chat') return route.fulfill({status:404})
    const { message, conversation_id, autonomy, choice } = req.postDataJSON()
    if (state.session.work_updates) expect(autonomy).toBe(true)
    expect(req.headers().accept).toBe('text/event-stream')
    if (state.history.length) expect(conversation_id).toBe(id)
    if (message === 'stop') {
      await new Promise(resolve => setTimeout(resolve, 1000))
      return route.fulfill({status:504})
    }
    if (message === 'fail' && !state.failed) {
      state.failed = true
      return route.fulfill({status:502})
    }
    const answer = '测试回答，<img src=x onerror=alert(1)>。'
    const revision = state.history.length + 1
    const suggestions = revision === 1 ? state.options : undefined
    state.history.push({ question:message, answer, revision, suggestions, choice })
    return route.fulfill({
      contentType:'text/event-stream',
      body:frame('meta',meta) + frame('delta',{text:answer}) + frame('done',{...meta,revision,suggestions,choice}),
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

test('send, resume, stop, retry and delete a conversation', async ({ context, page }) => {
  await mockChat(context)
  await page.goto('/chat')
  await send(page, '你好')
  await expect(page.getByText(/测试回答，<img/)).toBeVisible()
  await expect(page.getByText('查看链路')).toHaveAttribute('href', '/trace?id=' + meta.trace_id)
  await send(page, '第二轮')
  await expect(page.getByText('2 轮')).toBeVisible()
  await expect(page.locator('nav .pa-thread-title')).toHaveText('你好')
  await expect(page.locator('header span')).toHaveText('你好')
  await page.reload()
  await expect(page.locator('nav .pa-thread-title')).toHaveText('你好')
  await page.getByRole('button', { name:'新对话', exact:true }).click()
  await page.getByText('2 轮').click()
  await expect(page.getByText('第二轮')).toBeVisible()
  await send(page, 'stop')
  await page.getByLabel('停止生成').click()
  await expect(page.getByText('已停止生成')).toBeVisible()
  await send(page, 'fail')
  await expect(page.getByText('暂时无法连接模型，请稍后重试。')).toBeVisible()
  await page.getByText('重新发送').click()
  await expect(page.getByText('3 轮')).toBeVisible()
  await page.getByLabel(/^删除 /).click()
  await page.getByText('确认删除').click()
  await expect(page.getByText('暂无对话记录')).toBeVisible()
})

test('switching accounts and signing out clears other tabs', async ({ context, page }) => {
  const state = await mockChat(context)
  await page.goto('/chat')
  await send(page, 'A-only')
  await expect(page.getByText(/测试回答/)).toBeVisible()
  await page.getByRole('textbox').fill('private unsent draft')
  state.session = { session_id:'session-b', operator:false }
  state.history = []
  const second = await context.newPage()
  await second.goto('/')
  await expect(page.getByText('请求链路')).toHaveCount(0)
  await expect(page.getByText('A-only')).toHaveCount(0)
  await expect(page.getByRole('textbox')).toHaveValue('')
  await second.getByText('退出登录').click()
  for (const tab of [page, second]) await expect(tab.getByText('使用 GitHub 登录')).toBeVisible()
})

test('mobile login and operator-only navigation', async ({ context, page }) => {
  const state = await mockChat(context)
  state.session = null
  await page.setViewportSize({width:390, height:844})
  await page.goto('/trace')
  await expect(page.getByText('使用 GitHub 登录')).toHaveAttribute('href', '/auth/github?next=trace')
  state.session = {session_id:'b', operator:false}
  await page.reload()
  await expect(page.getByText('仅限运维人员访问')).toBeVisible()
  await page.getByText('返回聊天').click()
  await send(page, '手机')
  await expect(page.getByText(/测试回答/)).toBeVisible()
  await page.getByLabel('打开导航').click()
  await expect(page.getByText('1 轮')).toBeVisible()
  await expect(page.locator('.pa-thread-title')).toHaveText('手机')
  await expect(page.getByText('请求链路')).toHaveCount(0)
  expect(await page.evaluate(() => document.body.scrollWidth)).toBeLessThanOrEqual(390)
})

test('work is visible after reopening chat and keeps the current draft', async ({ context, page }) => {
  const state = await mockChat(context)
  state.session = {...sessionA, work_updates: true}
  await page.goto('/chat')
  await send(page, '请在后台帮我整理面试清单')
  await expect(page.getByText(/测试回答/)).toBeVisible()
  state.deliveries = [{target:id, at:1785578600000000, followup:{
    title:'已完成 · 面试清单', detail:'第一项 <img src=x>', target_kind:'workflow', target:id, outcome:'completed',
  }}]
  await page.reload()
  const updates = page.getByRole('region', {name:'最近的工作结果'})
  await expect(updates.getByText('第一项 <img src=x>')).toBeVisible()
  await expect(updates.locator('img')).toHaveCount(0)
  await page.getByRole('textbox').fill('接着做下一步')
  await updates.locator('summary').click()
  await expect(page.getByRole('textbox')).toHaveValue('接着做下一步')
  await expect(updates.locator('details')).toHaveCount(1)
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
  await expect(replies.getByRole('button')).toHaveCount(2)
  await page.getByRole('textbox').fill('我的草稿')
  await replies.getByRole('button', {name:second}).click()
  await expect(page.locator('.pa-question').last()).toHaveText(second)
  await expect(page.getByRole('textbox')).toHaveValue('我的草稿')
  await expect(page.getByLabel('停止生成')).toHaveCount(0)
  expect(state.history).toHaveLength(2)
  expect(state.history[1].choice).toEqual({revision:1, options:[2]})
  await page.reload()
  await page.getByRole('button', {name:'打开导航'}).click()
  await page.getByText('2 轮').click()
  await expect(replies.getByRole('button', {name:second})).toHaveAttribute('aria-pressed','true')
  await expect(replies.getByRole('button', {name:first})).toBeDisabled()
})
