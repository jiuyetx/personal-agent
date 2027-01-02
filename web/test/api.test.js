import { test } from 'node:test'
import assert from 'node:assert/strict'
import { request, streamChat, RequestError } from '../src/api.js'

const meta = { trace_id: 'b'.repeat(32), conversation_id: 'a'.repeat(32) }
const done = { ...meta, revision: 1 }
const frame = (type, payload) => 'event: ' + type + '\r\ndata: ' + JSON.stringify(payload) + '\r\n\r\n'
function response(text) {
  const body = new ReadableStream({
    start(controller) {
      for (const byte of new TextEncoder().encode(text)) controller.enqueue(Uint8Array.of(byte))
      controller.close()
    },
  })
  return new Response(body, { headers: { 'Content-Type': 'text/event-stream; charset=utf-8' } })
}

test('UTF-8, multiline content, fragmented CRLF and heartbeats', async () => {
  const received = []
  const data = frame('meta', meta) + ': keep-alive\n\n' + frame('delta', {text: '你\n好'}) + frame('done', done)
  assert.deepEqual(await streamChat(response(data), event => received.push(event)), done)
  assert.deepEqual(received, [{trace: meta.trace_id}, {text:'你\n好'}])
})

test('abort without done, inconsistent metadata and failed commits never count as success', async () => {
  for (const last of ['', frame('done', {...done, conversation_id:'c'.repeat(32)}), frame('error', {status:503})]) {
    await assert.rejects(streamChat(response(frame('meta',meta) + last), () => {}), RequestError)
  }
})

test('chat requests bypass caches and bind to the rendered session', async t => {
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    assert.equal(init.headers.get('X-Webchat-Session'), 'tab')
    assert.equal(init.cache, 'no-store')
    assert.equal(init.credentials, 'same-origin')
    return new Response('', {status:401})
  })
  await assert.rejects(request('/v1/chat', {session_id:'tab'}), {status:401})
})

const steps = [
  {stage:'received', label:'已收到，正在准备处理…', step:1},
  {stage:'thinking', label:'正在思考', step:2},
  {stage:'tool', label:'正在搜索邮件', step:3},
  {stage:'thinking', label:'正在思考', step:4},
  {stage:'answering', label:'正在生成回答', step:5},
]

test('progress is optional, ordered, bounded and restricted to validated labels', async () => {
  const received = []
  const invalid = [null, [], {}, {...steps[1], stage:'other'}, {...steps[1], stage:['thinking']},
    {...steps[1], label:42}, {...steps[1], label:'secret_title'}, {...steps[1], label:'啊'.repeat(200)},
    ...[false, 1, 0, 1.5, 65, '2'].map(step => ({...steps[1], step})), {...steps[0], step:2}]
  const input = frame('status',steps[0]) + frame('meta',meta) + 'event: status\ndata: {broken\n\n' +
    invalid.map(s => frame('status', s)).join('') + frame('delta',{text:'  '}) +
    steps.map(s => frame('status', {...s, ignored:'secret'}) + frame('status',s)).join('') +
    frame('status', {...steps[1], step:6}) + frame('delta',{text:'正文'}) + frame('done',done)
  assert.deepEqual(await streamChat(response(input), item => received.push(item)), done)
  assert.deepEqual(received, [{trace:meta.trace_id}, {text:'  '}, ...steps.map(status => ({status})), {text:'正文'}])
  for (const header of [{...meta, trace_id:[meta.trace_id]}, {...meta, conversation_id:'c'.repeat(32)}]) {
    const input = frame('meta',header) + frame('status',steps[0]) + frame('done',done)
    await assert.rejects(streamChat(response(input), () => assert.fail('unverified event'), meta.conversation_id), RequestError)
  }
})

test('a fragmented oversized status or late progress cannot break a legacy answer', async () => {
  const seen = []
  const stream = new ReadableStream({
    start(controller) {
      for (const part of [frame('meta',meta), 'event: status\r\ndata: ' + 'x'.repeat(257*1024) + '\r\n\r',
        '\n' + frame('delta',{text:'回答'}), frame('status',steps[0]), frame('done',done)]) {
        controller.enqueue(new TextEncoder().encode(part))
      }
      controller.close()
    },
  })
  const result = await streamChat(new Response(stream, {headers:{'Content-Type':'text/event-stream'}}), e => seen.push(e))
  assert.deepEqual(result, done)
  assert.deepEqual(seen, [{trace:meta.trace_id}, {text:'回答'}])
})

test('plan_step and plan_total are validated and new tool labels are whitelisted', async () => {
  const received = []
  const validPlan = [
    {stage:'received', label:'已收到，正在准备处理…', step:1, plan_step:1, plan_total:3},
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:2, plan_total:3},
    {stage:'tool', label:'正在查看日历空闲', step:3, plan_step:3, plan_total:3},
    {stage:'answering', label:'正在生成回答', step:4, plan_step:3, plan_total:3},
  ]
  const badPlan = [
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:0, plan_total:3},
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:4, plan_total:3},
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:1, plan_total:7},
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:1},
    {stage:'tool', label:'正在查询天气预报', step:2, plan_step:'1', plan_total:3},
  ]
  const input = frame('meta', meta) +
    frame('status', validPlan[0]) +
    badPlan.map(s => frame('status', s)).join('') +
    validPlan.slice(1).map(s => frame('status', s)).join('') +
    frame('delta', {text:'周末建议'}) + frame('done', done)
  assert.deepEqual(await streamChat(response(input), item => received.push(item)), done)
  assert.deepEqual(received, [{trace:meta.trace_id}, ...validPlan.map(status => ({status})), {text:'周末建议'}])
})
