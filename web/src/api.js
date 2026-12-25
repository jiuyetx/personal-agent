export class RequestError extends Error {
  constructor(status, trace = '') {
    super('Request failed')
    this.status = status
    this.trace = trace
  }
}

export async function request(path, session, init = {}) {
  const headers = new Headers(init.headers)
  if (session) headers.set('X-Webchat-Session', session.session_id)
  const response = await fetch(path, {
    ...init, headers, cache: 'no-store', credentials: 'same-origin', redirect: 'error',
  })
  if (!response.ok) throw new RequestError(response.status, response.headers.get('X-Trace-Id'))
  return response
}

const id = /^[0-9a-f]{32}$/

// Decode UTF-8 incrementally, including when a CRLF or a Chinese character
// straddles two network chunks. A closed connection alone never means success.
export async function streamChat(response, receive) {
  const fallback = response.headers.get('X-Trace-Id')
  if (response.headers.get('Content-Type')?.split(';')[0] !== 'text/event-stream' || !response.body) {
    throw new RequestError(0, fallback)
  }
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  let meta
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) throw new RequestError(0, fallback)
      buffer += value
      let separator
      while ((separator = /\r?\n\r?\n/.exec(buffer))) {
        const block = buffer.slice(0, separator.index)
        buffer = buffer.slice(separator.index + separator[0].length)
        const lines = block.split(/\r?\n/)
        const event = lines.find(line => line.startsWith('event:'))?.slice(6).trim()
        if (!['meta', 'delta', 'done', 'error'].includes(event)) continue
        const data = JSON.parse(lines.filter(line => line.startsWith('data:')).map(line => line.slice(5)).join('\n'))
        if (event === 'error') throw new RequestError(data.status, data.trace_id || fallback)
        if (event === 'meta') {
          if (meta || !id.test(data.trace_id) || !id.test(data.conversation_id)) throw new RequestError(0, fallback)
          meta = data
          receive({ trace: data.trace_id })
        } else if (!meta) {
          throw new RequestError(0, fallback)
        } else if (event === 'delta') {
          if (typeof data.text !== 'string') throw new RequestError(0, fallback)
          receive({ text: data.text })
        } else {
          if (data.trace_id !== meta.trace_id || data.conversation_id !== meta.conversation_id ||
              !Number.isSafeInteger(data.revision) || data.revision < 1) throw new RequestError(0, fallback)
          return data
        }
      }
      if (buffer.length > 256 * 1024) throw new RequestError(0, fallback)
    }
  } finally {
    await reader.cancel().catch(() => {})
  }
}

export function explain(error) {
  return ({
    400: '消息格式有误，请缩短内容再试。',
    403: '请求来源无法验证，请从本站重新登录。',
    404: '这段对话已不存在，请新建对话。',
    409: '对话已有新消息，请重新打开后再发送。',
    429: '已有消息在生成，或服务正忙。请稍后重试。',
    502: '暂时无法连接模型，请稍后重试。',
    503: '服务暂不可用，请稍后重试。',
    504: '回复超时，请先查看历史记录。',
  })[error.status] || '连接中断，请检查网络并确认历史记录。'
}
