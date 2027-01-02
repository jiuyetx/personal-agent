export class RequestError extends Error {
  constructor(status, trace = '', data = null) {
    super('Request failed')
    this.status = status
    this.trace = trace
    this.data = data
  }
}

export async function request(path, session, init = {}) {
  const headers = new Headers(init.headers)
  if (session) headers.set('X-Webchat-Session', session.session_id)
  const response = await fetch(path, {
    ...init, headers, cache: 'no-store', credentials: 'same-origin', redirect: 'error',
  })
  if (!response.ok) {
    let data = null
    try { data = await response.clone().json() } catch { /* non-JSON error body */ }
    throw new RequestError(response.status, response.headers.get('X-Trace-Id'), data)
  }
  return response
}

const id = /^[0-9a-f]{32}$/

const labels = new Map([
  ['received', ['已收到，正在准备处理…']],
  ['thinking', ['正在思考']],
  ['tool', ['正在搜索邮件', '正在读取邮件内容', '正在汇总邮件', '正在查看定时任务',
    '正在创建定时任务', '正在回忆相关信息', '正在查找历史对话', '正在读取本机信息', '正在处理相关数据',
    '正在搜索公开网页', '正在阅读网页正文', '正在查询天气预报', '正在查询节假日信息',
    '正在查看日历空闲', '正在检索可用工具', '正在执行精算']],
  ['answering', ['正在生成回答']],
])

// An optional extension must never turn a valid answer into a parse failure.
function decodeStatus(raw) {
  if (raw.length > 512 || new TextEncoder().encode(raw).length > 512) return
  let data
  try { data = JSON.parse(raw) } catch { return }
  const {stage, label, step, plan_step, plan_total} = data ?? {}
  if (typeof stage !== 'string' || typeof label !== 'string' || label.length > 96 ||
      !labels.get(stage)?.includes(label) || !Number.isSafeInteger(step) ||
      step < 1 || step > 64 || (stage === 'received') !== (step === 1)) return
  if (plan_step !== undefined || plan_total !== undefined) {
    if (!Number.isSafeInteger(plan_step) || !Number.isSafeInteger(plan_total) ||
        plan_step < 1 || plan_total < 1 || plan_total > 6 || plan_step > plan_total) return
    return {stage, label, step, plan_step, plan_total}
  }
  return {stage, label, step}
}

// Decode UTF-8 incrementally, including when a CRLF or a Chinese character
// straddles two network chunks. A closed connection alone never means success.
export async function streamChat(response, receive, expectedID) {
  const fallback = response.headers.get('X-Trace-Id')
  if (response.headers.get('Content-Type')?.split(';')[0] !== 'text/event-stream' || !response.body) {
    throw new RequestError(0, fallback)
  }
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  let meta
  let lastStep = 0
  let progressEnded = false
  let discardStatus = false
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) throw new RequestError(0, fallback)
      buffer += value
      let separator
      while ((separator = /\r?\n\r?\n/.exec(buffer))) {
        const block = buffer.slice(0, separator.index)
        buffer = buffer.slice(separator.index + separator[0].length)
        if (discardStatus) { discardStatus = false; continue }
        const lines = block.split(/\r?\n/)
        const event = lines.find(line => line.startsWith('event:'))?.slice(6).trim()
        if (!['meta', 'status', 'delta', 'done', 'error'].includes(event)) continue
        const raw = lines.filter(line => line.startsWith('data:')).map(line => line.slice(5)).join('\n')
        if (event === 'status') {
          if (!meta || progressEnded || block.length > 1024) continue
          const status = decodeStatus(raw)
          if (!status || status.step <= lastStep) continue
          lastStep = status.step
          progressEnded = status.stage === 'answering'
          receive({status})
          continue
        }
        const data = JSON.parse(raw)
        if (event === 'error') throw new RequestError(data.status, data.trace_id || fallback)
        if (event === 'meta') {
          if (meta || typeof data?.trace_id !== 'string' || !id.test(data.trace_id) ||
              typeof data.conversation_id !== 'string' || !id.test(data.conversation_id) ||
              (expectedID && data.conversation_id !== expectedID)) throw new RequestError(0, fallback)
          meta = data
          receive({ trace: data.trace_id })
        } else if (!meta) {
          throw new RequestError(0, fallback)
        } else if (event === 'delta') {
          if (typeof data.text !== 'string') throw new RequestError(0, fallback)
          if (data.text.trim()) progressEnded = true
          receive({ text: data.text })
        } else {
          if (data.trace_id !== meta.trace_id || data.conversation_id !== meta.conversation_id ||
              !Number.isSafeInteger(data.revision) || data.revision < 1) throw new RequestError(0, fallback)
          return data
        }
      }
      if (buffer.length > 1024 && (discardStatus || /^event:[ \t]*status[ \t]*\r?\n/.test(buffer))) {
        // Keep a possible split CRLF separator without retaining the payload.
        discardStatus = true
        buffer = buffer.slice(-3)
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
    429: '服务繁忙或已达到用量限制，请稍后再试。',
    502: '暂时无法连接模型，请稍后重试。',
    503: '服务暂不可用，请稍后重试。',
    504: '回复超时，请先查看历史记录。',
  })[error.status] || '连接中断，请检查网络并确认历史记录。'
}
