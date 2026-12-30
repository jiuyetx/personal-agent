import {expect, test} from '@playwright/test'

test('mobile workbench uploads evidence, runs a workflow and records feedback', async ({page}) => {
  await page.setViewportSize({width: 350, height: 740})
  const fileID = 'a'.repeat(32)
  const created = new Date().toISOString()
  let file, run
  await page.route('**/v1/**', async route => {
    const req = route.request()
    const path = new URL(req.url()).pathname
    if (path === '/v1/session') return route.fulfill({json: {session_id: 'workflow-fixture', operator: false}})
    expect(req.headers()['x-webchat-session']).toBe('workflow-fixture')
    if (path === '/v1/conversations') return route.fulfill({json: []})
    if (path === '/v1/timeline') return route.fulfill({json: {conversation_id: 'e'.repeat(32), revision: 0, more: false, items: []}})
    if (path === '/v1/knowledge') {
      if (req.method() === 'POST') {
        expect(req.postDataJSON()).toEqual({title: 'notes.md', text: 'Synthetic project notes'})
        file = {id: fileID, title: 'notes.md'}
        return route.fulfill({json: file})
      }
      return route.fulfill({json: file ? [file] : []})
    }
    if (path === '/v1/workflows') {
      if (req.method() === 'POST') {
        const input = req.postDataJSON()
        expect(input).toMatchObject({kind: 'web_brief', page: 'go-releases', query: 'project', summary: false})
        expect(input.id).toMatch(/^[a-f0-9]{32}$/)
        run = {
          id: input.id, kind: input.kind, status: 'completed', created_at: created,
          steps: [{name: 'report', done: true, attempts: 1}], usage: {calls: 0},
          artifacts: [{title: 'notes.md', source: 'knowledge:' + fileID, text: '<img onerror="alert(1)">'}],
        }
        return route.fulfill({json: run})
      }
      return route.fulfill({json: run ? [run] : []})
    }
    if (run && path === '/v1/workflows/' + run.id) {
      if (req.method() === 'POST') {
        expect(req.postDataJSON()).toEqual({action: 'rate', useful: true})
        run.useful = true
      }
      return route.fulfill({json: run})
    }
    if (path === '/v1/workflow-metrics') {
      return route.fulfill({json: [{kind: 'web_brief', total: 1, completed: 1, failed: 0, expired: 0,
        cancelled: 0, attempts: 3, retries: 0, useful: 1, rated: 1, model_calls: 0, model_tokens: 0}]})
    }
    throw new Error('Unexpected path ' + path)
  })
  await page.goto('/chat')
  await page.getByRole('button', {name: '工作流', exact: true}).click()
  const dialog = page.getByRole('dialog', {name: '工作流'})
  await dialog.getByRole('button', {name: '知识库', exact: true}).click()
  await dialog.locator('input[type=file]').setInputFiles({
    name: 'notes.md', mimeType: 'text/markdown', buffer: Buffer.from('Synthetic project notes'),
  })
  await dialog.getByRole('button', {name: '加入知识库'}).click()
  await expect(dialog.getByRole('button', {name: 'notes.md'})).toBeVisible()
  await dialog.getByRole('button', {name: '任务', exact: true}).click()
  await dialog.getByLabel('知识库关键词').fill('project')
  await dialog.getByRole('button', {name: '启动工作流'}).click()
  await dialog.getByText('1. notes.md', {exact: true}).click()
  await expect(dialog.getByText('<img onerror="alert(1)">')).toBeVisible()
  await expect(dialog.locator('img')).toHaveCount(0)
  await dialog.getByRole('button', {name: '有用', exact: true}).click()
  await expect(dialog.getByRole('button', {name: '有用', exact: true})).toHaveAttribute('aria-pressed', 'true')
  await dialog.getByRole('button', {name: '30 天统计', exact: true}).click()
  await expect(dialog.getByText(/有用 1\/1 份/)).toBeVisible()
  expect(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
})
