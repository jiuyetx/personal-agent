// The route runs on the proxied tunnel hostname. Same-host fetch goes to its
// origin. Never forward OAuth codes, cookies or prompts to the assets binding.
const pages = new Set(['/', '/chat', '/chat/', '/trace', '/trace/'])
const api = /^\/(?:auth\/(?:github(?:\/callback)?|logout)|v1\/(?:chat|interest-preview|timeline|followups|push|session|traces(?:\/owners)?|conversations(?:\/(?:search|[0-9a-f]{32}))?|memories(?:\/[0-9a-f]{32})?|tasks(?:\/[0-9a-f]{32})?|scheduled(?:\/[0-9a-f]{32})?|actions(?:\/[0-9a-f]{32})?|mail-rules(?:\/[0-9a-f]{32})?|goals(?:\/[0-9a-f]{32})?|knowledge(?:\/[0-9a-f]{32})?|ingest(?:\/[0-9a-f]{32})?|workflows(?:\/[0-9a-f]{32})?|workflow-metrics|today|feed|grants|device\/tool-result))$/
const defaultMaxBodyBytes = 32768
const ingestMaxBodyBytes = 4194304
const exactMethods = new Map([
  ['/v1/traces/metrics', 'GET'],
  ['/v1/auth/start', 'POST'], ['/v1/auth/finish', 'POST'], ['/v1/device/tool-result', 'POST'],
  ['/auth/google/login/callback', 'GET'], ['/auth/apple/login/callback', 'POST'],
  ['/auth/google/connectors/callback', 'GET'], ['/v1/connectors/accounts', 'GET'],
  ...['connect','finish','disconnect','list','alerts','digest','get','modify','prepare','send','events','createEvent'].map(op => ['/v1/connectors/' + op, 'POST'])
])
const staticFiles = /^\/(?:lake\.svg|mark\.svg|assets\/[\w.-]+\.(?:js|css|svg|woff2))$/

function reject(status) {
  return new Response(null, {status, headers: {'Cache-Control':'private, no-store'}})
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url)
    if (url.hostname !== env.WEBCHAT_HOST || url.protocol !== 'https:') return reject(400)
    const path = url.pathname
    const method = exactMethods.get(path)
    if (method && request.method !== method) return reject(405)
    if (api.test(path) || method) {
      if (!['GET','POST','DELETE'].includes(request.method)) return reject(405)
      if ((path === '/v1/grants' && request.method !== 'POST') ||
          (['/v1/timeline','/v1/followups','/v1/push'].includes(path) && request.method === 'DELETE') ||
          (path === '/v1/tasks' && request.method === 'DELETE') ||
          (path === '/v1/ingest' && request.method === 'DELETE') ||
          (path.startsWith('/v1/ingest/') && request.method === 'POST')) return reject(405)
      if (path === '/v1/ingest' && request.method === 'POST') {
        if (request.headers.has('transfer-encoding')) return reject(400)
        const rawLen = request.headers.get('content-length')
        if (rawLen === null) return reject(411)
        if (!/^\d+$/.test(rawLen)) return reject(400)
        const len = Number(rawLen)
        if (!Number.isSafeInteger(len) || len === 0) return reject(400)
        if (len > ingestMaxBodyBytes) return reject(413)
      } else {
        const rawLen = request.headers.get('content-length')
        if (rawLen !== null) {
          if (!/^\d+$/.test(rawLen)) return reject(400)
          if (Number(rawLen) > defaultMaxBodyBytes) return reject(413)
        }
      }
      try {
        // Preserve Set-Cookie and the streaming body, including disconnects.
        return await fetch(request, { redirect: 'manual', cache: 'no-store' })
      } catch {
        return reject(502)
      }
    }
    if (!['GET','HEAD'].includes(request.method) || (!pages.has(path) && !staticFiles.test(path))) return reject(404)
    const asset = new URL(pages.has(path) ? '/index.html' : path, url.origin)
    const res = await env.ASSETS.fetch(new Request(asset, {method:request.method}))
    const headers = new Headers(res.headers)
    headers.set('Referrer-Policy','no-referrer')
    headers.set('X-Content-Type-Options','nosniff')
    headers.set('X-Frame-Options','DENY')
    headers.set('Content-Security-Policy', "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; connect-src 'self'; form-action 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'")
    // Keep the audited HTML and bundles intact, including on CDNs that inject analytics.
    headers.set('Cache-Control', path.startsWith('/assets/')
      ? 'public, max-age=31536000, immutable, no-transform'
      : 'no-cache, no-transform')
    return new Response(res.body, {status:res.status, headers})
  }
}
