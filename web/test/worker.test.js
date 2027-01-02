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
  assert.equal(result.headers.get('cache-control'), 'no-cache, no-transform')
  assert.match(result.headers.get('content-security-policy'), /script-src 'self';/)
  assert.equal(result.headers.get('referrer-policy'), 'no-referrer')
})

test('hashed assets stay immutable and cannot be transformed by intermediaries', async () => {
  const ASSETS = { async fetch() { return new Response('bundle') } }
  for (const path of ['/assets/index-test.js', '/assets/Trace-CAE7G2HH.js', '/assets/Workflows-D31S9kY6.css', '/assets/Tasks-B17RfPgG.js']) {
    const result = await worker.fetch(new Request(origin + path), { ...env, ASSETS })
    assert.equal(result.status, 200)
    assert.equal(result.headers.get('cache-control'), 'public, max-age=31536000, immutable, no-transform')
    assert.match(result.headers.get('content-security-policy'), /script-src 'self';/)
  }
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

test('task management only forwards supported routes, preserving the session binding', async t => {
  const id = 'a'.repeat(32)
  const forwarded = []
  t.mock.method(globalThis, 'fetch', async (req, opts) => {
    assert.equal(req.headers.get('X-Webchat-Session'), 'page')
    assert.equal(opts.cache, 'no-store')
    forwarded.push(req.method + ' ' + new URL(req.url).pathname)
    return new Response(null, { status: 204 })
  })
  const send = async (method, path) => worker.fetch(new Request(origin + path,
    { method, headers: { 'X-Webchat-Session': 'page' } }), env)
  for (const [path, methods] of [['/v1/grants',['POST']], ['/v1/tasks',['GET','POST']], ['/v1/tasks/'+id,['GET','POST','DELETE']],
      ['/v1/traces/owners',['GET']], ['/v1/traces/metrics',['GET']], ['/v1/conversations/search',['GET']], ['/v1/conversations/'+id,['GET','DELETE']],
      ['/v1/memories',['GET','POST']], ['/v1/memories/'+id,['POST','DELETE']],
      ['/v1/scheduled',['GET','POST']], ['/v1/scheduled/'+id,['POST']], ['/v1/today',['GET']],
      ['/v1/feed',['GET','POST']], ['/v1/timeline',['GET','POST']], ['/v1/followups',['GET','POST']], ['/v1/push',['GET','POST']], ['/v1/actions',['GET']], ['/v1/actions/'+id,['GET','POST']],
      ['/v1/mail-rules',['GET','POST']], ['/v1/mail-rules/'+id,['DELETE']],
      ['/v1/goals',['GET','POST']], ['/v1/goals/'+id,['GET','POST']],
      ['/v1/workflows',['GET','POST']], ['/v1/workflows/'+id,['GET','POST']], ['/v1/workflow-metrics',['GET']],
      ['/v1/knowledge',['GET','POST']], ['/v1/knowledge/'+id,['GET','DELETE']]]) {
    for (const method of methods) {
      assert.equal((await send(method, path)).status, 204)
      assert.equal(forwarded.at(-1), method + ' ' + path)
    }
  }
  assert.equal((await send('DELETE','/v1/tasks')).status, 405)
  assert.equal((await send('GET','/v1/grants')).status, 405)
  assert.equal((await send('DELETE','/v1/timeline')).status, 405)
  assert.equal((await send('POST','/v1/traces/metrics')).status, 405)
  assert.equal((await send('DELETE','/v1/traces/metrics')).status, 405)
  for (const path of ['/v1/grants/other', '/v1/tasks/other', '/v1/tasks/'+id+'/approve', '/v1/workflows/' + id + '/retry', '/v1/knowledge/not-an-id', '/v1/traces/metrics/extra']) {
    assert.equal((await send('POST',path)).status, 404)
  }
  assert.equal(forwarded.length, 46)
})

test('POST /v1/ingest allows up to 4 MiB with strict Content-Length validation while keeping other routes at 32 KiB', async t => {
  const id = 'b'.repeat(32)
  const forwarded = []
  t.mock.method(globalThis, 'fetch', async (req, opts) => {
    assert.equal(opts.cache, 'no-store')
    assert.equal(opts.redirect, 'manual')
    forwarded.push(req.method + ' ' + new URL(req.url).pathname + ' ' + (req.headers.get('content-length') ?? '-'))
    return new Response(null, { status: 204 })
  })

  // Exact 4 MiB POST /v1/ingest succeeds.
  assert.equal((await worker.fetch(new Request(origin + '/v1/ingest', {
    method: 'POST',
    headers: { 'content-length': '4194304', 'content-type': 'multipart/form-data; boundary=abc' },
  }), env)).status, 204)
  assert.equal(forwarded.at(-1), 'POST /v1/ingest 4194304')

  // GET /v1/ingest, GET /v1/ingest/{id}, DELETE /v1/ingest/{id} are forwarded.
  for (const [method, path] of [['GET', '/v1/ingest'], ['GET', '/v1/ingest/' + id], ['DELETE', '/v1/ingest/' + id]]) {
    assert.equal((await worker.fetch(new Request(origin + path, { method }), env)).status, 204)
    assert.equal(forwarded.at(-1), method + ' ' + path + ' -')
  }

  // Missing, zero, malformed, chunked, or >4 MiB Content-Length on POST /v1/ingest are rejected.
  for (const [headers, expected] of [
    [{}, 411],
    [{ 'content-length': '' }, 400],
    [{ 'content-length': '0' }, 400],
    [{ 'content-length': '-1' }, 400],
    [{ 'content-length': '1e3' }, 400],
    [{ 'content-length': '100, 100' }, 400],
    [{ 'content-length': '1024', 'transfer-encoding': 'chunked' }, 400],
    [{ 'content-length': '4194305' }, 413],
  ]) {
    assert.equal((await worker.fetch(new Request(origin + '/v1/ingest', { method: 'POST', headers }), env)).status, expected)
  }

  // Method & path restrictions on /v1/ingest.
  assert.equal((await worker.fetch(new Request(origin + '/v1/ingest', { method: 'DELETE' }), env)).status, 405)
  assert.equal((await worker.fetch(new Request(origin + '/v1/ingest/' + id, { method: 'POST', headers: { 'content-length': '10' } }), env)).status, 405)
  assert.equal((await worker.fetch(new Request(origin + '/v1/ingest/not-an-id', { method: 'GET' }), env)).status, 404)

  // Other /v1/* routes still strictly enforce 32 KiB limit (4194304 must be rejected with 413).
  assert.equal((await worker.fetch(new Request(origin + '/v1/chat', {
    method: 'POST',
    headers: { 'content-length': '32769' },
  }), env)).status, 413)
  assert.equal((await worker.fetch(new Request(origin + '/v1/knowledge', {
    method: 'POST',
    headers: { 'content-length': '4194304' },
  }), env)).status, 413)
  assert.equal((await worker.fetch(new Request(origin + '/v1/chat', {
    method: 'POST',
    headers: { 'content-length': 'abc' },
  }), env)).status, 400)
  assert.equal(forwarded.length, 4)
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
    ['/v1/connectors/digest','GET',405], ['/v1/connectors/alerts','GET',405], ['/v1/connectors/send','GET',405], ['/v1/connectors/send','DELETE',405],
    ['/v1/connectors/invented','POST',404], ['/auth/google/connectors/callback','POST',405]
  ]) {
    assert.equal((await worker.fetch(new Request(origin + path,{method}),env)).status,code)
  }
  for (const op of ['finish','disconnect','list','alerts','digest','get','modify','prepare','send','events','createEvent']) {
    assert.equal((await worker.fetch(new Request(origin + '/v1/connectors/' + op, { method: 'POST' }), env)).status, 204)
  }
  assert.equal(seen.length, 14)
})

test('social login forwards only exact methods, preserving callbacks and the Webchat cookie', async t => {
  const redirect = 'personalagent-login://oauth/complete?state=sample&ticket=example'
  const cookie = '__Host-pa_session=sample; Path=/; Secure; HttpOnly; SameSite=Lax'
  const forward = t.mock.method(globalThis, 'fetch', async (req, opts) => {
    assert.equal(opts.cache, 'no-store')
    assert.equal(opts.redirect, 'manual')
    if (new URL(req.url).pathname.endsWith('/callback')) {
      return new Response(null, { status: 303, headers: { Location: redirect } })
    }
    return new Response('{}', { headers: { 'Set-Cookie': cookie } })
  })

  for (const [path, method, body] of [
    ['/v1/auth/start', 'POST', '{"provider":"google","challenge":"sample"}'],
    ['/v1/auth/finish', 'POST', '{"state":"sample","ticket":"example","verifier":"test"}'],
    ['/auth/google/login/callback?state=sample&code=synthetic', 'GET'],
    ['/auth/apple/login/callback', 'POST', 'state=sample&code=synthetic%2Bvalue'],
  ]) {
    const headers = path.startsWith('/v1/')
      ? { 'Content-Type': 'application/json', Origin: origin }
      : body ? { 'Content-Type': 'application/x-www-form-urlencoded' } : {}
    const request = new Request(origin + path, { method, body, headers })
    const result = await worker.fetch(request, env)
    const sent = forward.mock.calls.at(-1).arguments[0]
    assert.equal(sent.url, origin + path)
    assert.equal(sent.method, method)
    for (const [header, value] of Object.entries(headers)) assert.equal(sent.headers.get(header), value)
    if (body) assert.equal(await sent.text(), body)
    if (path.startsWith('/auth/')) {
      assert.equal(result.status, 303)
      assert.equal(result.headers.get('location'), redirect)
    } else {
      assert.equal(result.headers.get('set-cookie'), cookie)
    }
    for (const wrong of ['GET', 'POST', 'HEAD', 'DELETE'].filter(m => m !== method)) {
      assert.equal((await worker.fetch(new Request(origin + path, { method: wrong }), env)).status, 405)
    }
  }
  for (const path of ['/v1/auth/unknown', '/v1/auth/start/', '/auth/other/login/callback', '/auth/apple/login/callback/']) {
    assert.equal((await worker.fetch(new Request(origin + path, { method: 'POST' }), env)).status, 404)
  }
  const tooLarge = new Request(origin + '/auth/apple/login/callback', {
    method: 'POST', headers: { 'content-length': '32769' },
  })
  assert.equal((await worker.fetch(tooLarge, env)).status, 413)
  assert.equal(forward.mock.callCount(), 4)
})

test('the edge forwards individual status frames before upstream completion and passes cancellation back', {timeout:3000}, async t => {
  let source
  let cancelled = false
  const body = new ReadableStream({
    start(controller) { source = controller },
    cancel() { cancelled = true },
  })
  t.mock.method(globalThis, 'fetch', async () => new Response(body, {headers:{'Content-Type':'text/event-stream'}}))
  const response = await worker.fetch(new Request(origin + '/v1/chat', {method:'POST'}), env)
  const reader = response.body.getReader()
  for (const stage of ['received', 'thinking', 'tool']) {
    const chunk = new TextEncoder().encode('event: status\ndata: ' + JSON.stringify({stage}) + '\n\n')
    source.enqueue(chunk)
    assert.deepEqual(await reader.read(), {value:chunk, done:false})
  }
  await reader.cancel()
  assert.equal(cancelled, true)
})
