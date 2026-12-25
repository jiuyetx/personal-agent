import { test, expect } from '@playwright/test'

const id = 'c'.repeat(32)
const sample = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='
const code = 'public class Hello {\n    String msg = "' + '界'.repeat(55) + '";\n}'

async function openChat(page, answer, question='测试问题') {
  await page.route('**/v1/session', route => route.fulfill({json:{session_id:'demo',operator:false}}))
  await page.route('**/v1/conversations', route => route.fulfill({json:[
    {conversation_id:id,revision:1,updated_at:'2026-12-01T12:00:00Z'},
  ]}))
  await page.route('**/v1/conversations/'+id, route => route.fulfill({json:[{revision:1, question, answer}]}))
  await page.goto('/chat')
  if (page.viewportSize().width < 761) await page.getByLabel('打开导航').click()
  await page.getByText('1 轮').click()
  await expect(page.locator('.pa-answer-text')).toBeVisible()
}

test('code fences, exact copy, wrapping, inline code and long mobile messages',async({ page, context })=>{
  await context.grantPermissions(['clipboard-write','clipboard-read'])
  await page.setViewportSize({width:375,height:800})
  await openChat(page, ['**示例**：调用 `print()`','```java',code,'```','```custom','<a>原样</a>','```'].join('\n'),'```sql\nSELECT 1;\n```')
  await expect(page.locator('.pa-question pre .hljs-keyword')).toHaveText('SELECT')
  await expect(page.locator('p code')).toHaveText('print()')
  const block=page.locator('.pa-answer .pa-code').first()
  await expect(block.locator('.hljs-keyword').first()).toHaveText('public')
  await expect(block.locator('code')).toHaveText(code)
  await expect(page.locator('.pa-answer .pa-code').last().locator('code')).toHaveText('<a>原样</a>')
  await block.getByText('复制代码').click()
  expect(await page.evaluate(()=>navigator.clipboard.readText())).toBe(code)
  const overflows=()=>block.locator('pre').evaluate(el=>el.scrollWidth>el.clientWidth)
  expect(await overflows()).toBe(true)
  await block.getByText('换行').click()
  expect(await overflows()).toBe(false)
  expect(await page.locator('.pa-log').evaluate(el=>el.scrollWidth<=el.clientWidth)).toBe(true)
})

test('external images require consent, omit referrer and open a dismissible preview',async({page})=>{
  const images=[]
  await page.route('https://images.example.org/**',route=>{
    images.push(route.request().headers())
    return route.fulfill({body:Buffer.from(sample.split(',')[1],'base64'),contentType:'image/png'})
  })
  await openChat(page, '![海边](https://images.example.org/beach.jpg)\n\nhttps://images.example.org/second.png\n\n![星星]('+sample+')')
  await expect(page.getByRole('button',{name:/加载外部图片/})).toHaveCount(2)
  await expect(page.getByRole('button',{name:/放大图片 · 星星/})).toBeVisible()
  expect(images.length).toBe(0)
  await page.getByRole('button',{name:/加载外部图片.*海边/}).click()
  const photo=page.getByRole('button',{name:/放大图片 · 海边/})
  await expect.poll(()=>photo.locator('img').evaluate(img=>img.naturalWidth)).toBe(1)
  expect(images.length).toBeGreaterThan(0)
  for(const req of images)expect(req.referer).toBeUndefined()
  await photo.click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
})

test('raw HTML stays inert, unsafe scheme, inline SVG and authenticated paths cannot become images',async({page})=>{
  await openChat(page, '<img src=x onerror=alert(1)>\n\n[点我](javascript:alert(1))\n\n![危险](data:image/svg+xml;base64,PHN2Zy8+)\n\n![会话](/v1/session)\n\n![跟踪](//example.org/p.png)')
  const message=page.locator('.pa-answer-text')
  await expect(message.locator('img, a, script')).toHaveCount(0)
  await expect(message.locator('.pa-image-error')).toHaveCount(3)
  await expect(message).toContainText('<img src=x onerror=alert(1)>')
})
