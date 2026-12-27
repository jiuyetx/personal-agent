// The route runs on the proxied tunnel hostname. Same-host fetch goes to its
// origin. Never forward OAuth codes, cookies or prompts to the assets binding.
const pages = new Set(['/', '/chat', '/chat/', '/trace', '/trace/'])
const api = /^\/(?:auth\/(?:github(?:\/callback)?|logout)|v1\/(?:chat|session|traces(?:\/owners)?|conversations(?:\/(?:search|[0-9a-f]{32}))?|memories(?:\/[0-9a-f]{32})?|tasks(?:\/[0-9a-f]{32})?|grants))$/
const connectors = new Map([
  ['/auth/google/connectors/callback', 'GET'], ['/v1/connectors/accounts', 'GET'],
  ...['connect','finish','disconnect','list','get','modify','prepare','send','events','createEvent'].map(op => ['/v1/connectors/' + op, 'POST'])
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
    if (connectors.has(path) && request.method !== connectors.get(path)) return reject(405)
    if (api.test(path) || connectors.has(path)) {
      if (!['GET','POST','DELETE'].includes(request.method)) return reject(405)
      if (Number(request.headers.get('content-length')) > 32768) return reject(413)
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
    headers.set('Cache-Control', path.startsWith('/assets/') ? 'public, max-age=31536000, immutable' : 'no-cache')
    return new Response(res.body, {status:res.status, headers})
  }
}
