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
