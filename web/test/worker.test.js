import { test } from 'node:test'
import assert from 'node:assert/strict'
import worker from '../edge/worker.js'

const origin = 'https://chat.example.test'
const env = { WEBCHAT_HOST: 'chat.example.test' }

test('static assets never receive query data, cookies or OAuth state', async () => {
  const ASSETS = { async fetch(req) {
    assert.equal(req.url, origin + '/index.html')
    assert.equal(req.headers.get('cookie'), null)
    return new Response('ok')
  } }
  const result = await worker.fetch(new Request(origin + '/chat?code=synthetic', {
    headers: { Cookie: 'private=synthetic' },
  }), { ...env, ASSETS })
  assert.equal(result.headers.get('cache-control'), 'no-cache')
  assert.equal(result.headers.get('referrer-policy'), 'no-referrer')
})

test('edge rejects unexpected hosts, paths and oversized bodies', async () => {
  for (const [url, init, status] of [
    ['https://other.example.test/chat', {}, 400],
    [origin + '/v1/other', {}, 404],
    [origin + '/chat', { method: 'POST' }, 404],
    [origin + '/v1/chat', { method: 'POST', headers: { 'content-length': '32769' } }, 413],
  ]) {
    assert.equal((await worker.fetch(new Request(url, init), env)).status, status)
  }
})

test('chat preserves streaming response and bypasses caches', async t => {
  const response = new Response('data: hello\n\n', { headers: { 'content-type': 'text/event-stream' } })
  t.mock.method(globalThis, 'fetch', async (req, opts) => {
    assert.equal(req.url, origin + '/v1/chat')
    assert.equal(opts.cache, 'no-store')
    assert.equal(opts.redirect, 'manual')
    return response
  })
  assert.equal(await worker.fetch(new Request(origin + '/v1/chat', { method: 'POST' }), env), response)
})

test('Google connectors use an exact route allowlist, no asset fallback or automatic redirects', async t => {
  const seen = []
  t.mock.method(globalThis, 'fetch', async (req, opts) => {
    assert.equal(opts.cache, 'no-store')
    assert.equal(opts.redirect, 'manual')
    seen.push(req.url)
    return new Response(null, {status: 204})
  })
  for (const [path,method,code] of [
    ['/auth/google/connectors/callback?state=sample&code=synthetic','GET',204],
    ['/v1/connectors/accounts','GET',204], ['/v1/connectors/connect','POST',204],
    ['/v1/connectors/send','GET',405], ['/v1/connectors/send','DELETE',405],
    ['/v1/connectors/invented','POST',404], ['/auth/google/connectors/callback','POST',405]
  ]) {
    assert.equal((await worker.fetch(new Request(origin + path,{method}),env)).status,code)
  }
  for (const op of ['finish','disconnect','list','get','modify','prepare','send','events','createEvent']) {
    assert.equal((await worker.fetch(new Request(origin + '/v1/connectors/' + op, { method: 'POST' }), env)).status, 204)
  }
  assert.equal(seen.length, 12)
})
