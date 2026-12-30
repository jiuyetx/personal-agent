import { expect, test } from '@playwright/test'

const id = 'a'.repeat(32), trace = 'b'.repeat(32), taskID = 'c'.repeat(32)
const tool = 'conversation.export'
const user = {session_id:'page-A', operator:false}
const saved = {conversation_id:id, revision:22, title:'本周工作清单', updated_at:new Date().toISOString()}
const record = {
  id:taskID, tool, conversation_id:id, revision:22, status:'pending', attempts:0, trace_id:trace,
  created_at:new Date().toISOString(), expires_at:new Date(Date.now()+900000).toISOString(),
}
const result = '# 我的任务\n<img src="/ignored">'

async function setup(page, {operator=false, seed}={}) {
  const state = {session:{...user,operator}, grants:{[tool]:Boolean(seed)}, tasks:seed ? [seed] : [], writes:[], reads:0}
  await page.route('**/v1/**', async route => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if (path === '/v1/session') return route.fulfill({json:state.session})
    if (req.headers()['x-webchat-session'] !== state.session.session_id) return route.fulfill({status:401})
    if (path === '/v1/timeline') return route.fulfill({json:{
      conversation_id:id, revision:22, more:false,
      items:[{kind:'turn', target:id, at:Date.now() * 1000,
        turn:{revision:22, question:'计划', answer:'已完成'}}],
    }})
    if (path === '/v1/conversations') return route.fulfill({json:[saved]})
    if (req.method() === 'GET') {
      if (path === '/v1/tasks') return route.fulfill({json:{grants:state.grants,tasks:state.tasks}})
      if (path === '/v1/tasks/'+taskID) {
        state.reads++
        return route.fulfill({json:{...state.tasks[0],result}})
      }
    }
    const payload = req.postDataJSON()
    state.writes.push([req.method(),path,payload])
    if (state.conflict) return route.fulfill({status:409})
    if (path === '/v1/grants') {
      state.grants[payload.tool] = payload.enabled
      if (!payload.enabled && state.tasks[0]?.status === 'pending') state.tasks[0].status='cancelled'
      return route.fulfill({body:'null'})
    }
    if (path === '/v1/tasks') state.tasks = [{...record}]
    if (path === '/v1/tasks/'+taskID) {
      if (req.method() === 'DELETE') { state.tasks=[]; return route.fulfill({body:'null'}) }
      const t = state.tasks[0]
      t.status = ({approve:'completed', reject:'rejected', retry:'completed',cancel:'cancelled'})[payload.action]
      if (t.status === 'completed') t.attempts++
    }
    return route.fulfill({json:state.tasks[0]})
  })
  await page.goto('/chat')
  return state
}

const button = (page,name) => page.getByRole('button',{name,exact:true})
const open = page => button(page,'任务与授权').click()

test('grant, request for a specific conversation revision, approve once, view and erase', async ({page}) => {
  const state = await setup(page)
  await expect(page.getByText('已完成')).toBeVisible()
  await open(page)
  const toggle = page.getByRole('switch',{name:'导出对话授权'})
  const create = button(page,'创建任务 导出对话')
  await expect(create).toBeDisabled()
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked','true')
  await create.click()
  await expect(page.getByText('待审批',{exact:true})).toBeVisible()
  await expect(page.getByText(/第 3–22 轮/)).toBeVisible()
  expect(state.writes).toEqual([
    ['POST','/v1/grants',{tool,enabled:true}],
    ['POST','/v1/tasks',{tool,conversation_id:id,revision:22}],
  ])
  await button(page,'批准并执行').click()
  await expect(button(page,'查看结果')).toBeVisible()
  expect(state.writes.at(-1)).toEqual(['POST','/v1/tasks/'+taskID,{action:'approve',attempts:0}])
  expect(state.reads).toBe(0)
  await expect(page.getByText('查看链路')).toHaveCount(0)
  await button(page,'查看结果').click()
  await expect(page.locator('dialog pre')).toHaveText(result)
  expect(state.reads).toBe(1)
  await expect(page.locator('dialog img')).toHaveCount(0)
  const downloaded = page.waitForEvent('download')
  await button(page,'下载 Markdown').click()
  expect((await downloaded).suggestedFilename()).toBe('conversation.md')
  await button(page,'删除任务 导出对话').click()
  expect(state.writes).toHaveLength(3)
  await button(page,'确认删除').click()
  await expect(page.getByText('暂无任务')).toBeVisible()
  expect(state.writes.at(-1).slice(0,2)).toEqual(['DELETE','/v1/tasks/'+taskID])
})

test('mobile operator can revoke grants, reject, cancel and retry without replay on conflict', async ({page}) => {
  await page.setViewportSize({width:320,height:720})
  const state = await setup(page,{operator:true,seed:{...record}})
  await open(page)
  await expect(page.getByText('查看链路')).toHaveAttribute('href','/trace?id='+trace)
  await expect(button(page,'创建任务 导出对话')).toBeEnabled()
  const toggle = page.getByRole('switch',{name:'导出对话授权'})
  await toggle.click()
  expect(state.writes).toHaveLength(0)
  await button(page,'确认撤销').click()
  await expect(page.getByText('已取消')).toBeVisible()
  await expect(toggle).toHaveAttribute('aria-checked','false')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked','true')
  const refresh = button(page,'刷新任务列表')
  for (const [name,status] of [['拒绝','已拒绝'],['取消任务','已取消']]) {
    state.tasks = [{...record}]
    await refresh.click()
    await button(page,name).click()
    await expect(page.getByText(status)).toBeVisible()
  }
  state.tasks = [{...record,status:'failed',attempts:1}]
  await refresh.click()
  await expect(button(page,'批准重试')).toBeVisible()
  expect(await page.locator('dialog').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  state.conflict = true
  await button(page,'批准重试').click()
  await expect(page.getByRole('alert')).toContainText('已有变化')
  state.conflict = false
  await refresh.click()
  await expect(button(page,'批准重试')).toBeVisible()
  expect(state.writes.filter(([, , v])=> v.action === 'retry')).toHaveLength(1)
  await button(page,'批准重试').click()
  await expect(button(page,'查看结果')).toBeVisible()
  expect(state.writes.at(-1)[2]).toEqual({action:'retry',attempts:1})
})

test('a session change clears displayed task results and closes the dialog', async ({page}) => {
  const state = await setup(page,{seed:{...record,status:'completed',attempts:1}})
  await open(page)
  await button(page,'查看结果').click()
  await expect(page.locator('dialog pre')).toHaveText(result)
  state.session = {session_id:'page-B',operator:false}
  state.tasks=[]
  state.grants={}
  await button(page,'刷新任务列表').click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await open(page)
  await expect(page.getByText('暂无任务')).toBeVisible()
  await expect(page.locator('dialog pre')).toHaveCount(0)
  await expect(page.getByRole('switch',{name:'导出对话授权'})).toHaveAttribute('aria-checked','false')
})
