import { isTask } from './traceActivity.js'

const failures = {
  budget: '预算拦截', busy: '服务繁忙', not_ready: '模型未就绪', upstream: '上游异常',
  interrupted: '输出中断', timeout: '请求超时', cancelled: '请求取消',
  offline: '服务离线', invalid: '格式无效',
}

export function callStatus(call) {
  if (call.ok) return '成功'
  return Object.hasOwn(failures, call.failure) ? failures[call.failure] : '调用失败'
}

export const modelHopLabels = { link: '中继连接', relay: 'Mac 模型中继', ollama: 'Ollama' }

const hopCodes = {
  ok: '成功', route: '中继路由不匹配', media: '请求媒体类型或请求头不受支持',
  busy: '服务繁忙或暂不可用', body_read: '中继读取请求失败', body_limit: '请求体超过中继限制',
  schema: '请求 JSON 与中继协议不匹配', model_denied: '模型不在中继允许列表',
  options: '推理选项不符合中继要求', tool_schema: '工具定义不符合中继要求',
  messages: '消息结构不符合中继要求', system_prompt: '系统提示与中继版本不兼容',
  history_limit: '历史消息超过中继限制', internal: '中继封装请求失败',
  cancelled: '请求已取消', timeout: '等待超时', connection_refused: '连接被拒绝',
  connection_reset: '连接被重置', connection_closed: '连接在响应完成前关闭',
  unreachable: '网络不可达', transport_error: '传输失败', result_missing: '未收到 Ollama 诊断结果',
  relay_write: '中继写回失败', http_error: 'Ollama 返回 HTTP 错误', not_found: 'Ollama 模型或接口未找到',
  inference_error: 'Ollama 报告推理错误', invalid_response: 'Ollama 返回格式无效',
  incomplete_stream: 'Ollama 未发送完整响应', response_limit: 'Ollama 响应超过限制',
  memory_limit: 'Ollama 报告模型所需内存不足', runner_stopped: 'Ollama 推理进程意外退出',
  tools_unsupported: 'Ollama 模型不支持工具调用', bad_request: 'Ollama 拒绝请求',
  request_limit: '请求超过 Ollama 大小限制',
}

export function hopCodeLabel(code) {
  return Object.hasOwn(hopCodes, code) ? hopCodes[code] : '未知结果'
}

export function modelHopStatus(hop) {
  const label = hopCodeLabel(hop.code)
  return Number.isInteger(hop.http_status) ? label + ' · HTTP ' + hop.http_status : label
}

// A blocked attempt never reached the provider. A legacy trace with no usage
// counters is unknown, even when its inference span completed successfully.
export function callTokens(call) {
  if (call.failure === 'budget') return 0
  const { input_tokens: input, output_tokens: output } = call
  if (![input, output].every(n => Number.isSafeInteger(n) && n >= 0)) return null
  return input + output
}

export function usageFor(rows) {
  const calls = []
  let measured = 0, input = 0, output = 0, estimated = 0, missing = 0, blocked = 0
  for (const row of rows) {
    if (!row.model_calls?.length && !isTask(row)) missing++
    for (const call of row.model_calls ?? []) {
      if (call.failure === 'budget') {
        blocked++
        continue
      }
      calls.push(call)
      if (callTokens(call) == null) {
        missing++
        continue
      }
      measured++
      input += call.input_tokens
      output += call.output_tokens
      if (call.estimated) estimated++
    }
  }
  const known = measured > 0 || (blocked > 0 && missing === 0)
  return { calls, input, output, estimated, missing, blocked, total: known ? input + output : null }
}

export const count = value => value == null ? '—' : value.toLocaleString('zh-CN')

export function usageLabel(usage) {
  if (usage.total == null) return '无用量记录'
  const tags = []
  if (usage.estimated) tags.push('含 ' + usage.estimated + ' 次估算')
  if (usage.missing) tags.push('部分记录缺失')
  if (usage.blocked) tags.push('拦截 ' + usage.blocked + ' 次')
  return tags.join(' · ') || '模型实测'
}

export function elapsed(us) {
  if (!Number.isFinite(us)) return '—'
  if (us < 1000) return us + ' μs'
  if (us < 1000000) return (us / 1000).toFixed(2) + ' ms'
  return (us / 1000000).toFixed(3) + ' s'
}

export const stages = {
  session: '身份校验',
  validate: '参数校验',
  admission: '并发检查',
  history: '会话准备',
  context: '上下文整理',
  memory: '读取记忆',
  'memory.remember': '保存记忆',
  'tools.loop': '工具循环',
  'tools.calendar_retry': '日历核验重试',
  'device.roundtrip': '设备往返',
  'ollama.chat': '模型推理',
  commit: '保存对话',
  suggestions: '建议生成',
  'task.plan': '任务识别',
  'task.create': '创建后台任务',
  'task.render': '生成结果',
  'task.verify': '核验结果',
  'task.compensate': '失败补偿',
  policy: '权限策略',
  'tool.google_calendar': '工具 · 日历',
  'tool.device_events': '工具 · 设备日程',
  'tool.google_accounts': '工具 · Google 账号',
  'tool.gmail_search': '工具 · 搜索邮件',
  'tool.gmail_read': '工具 · 读取邮件',
  'tool.gmail_digest': '工具 · 邮件摘要',
  'tool.memory_search': '工具 · 检索记忆',
  'tool.conversation_search': '工具 · 搜索历史',
  'tool.knowledge_search': '工具 · 检索资料库',
  'tool.schedule_list': '工具 · 查看定时任务',
  'tool.schedule_create': '工具 · 创建定时任务',
  'tool.device': '工具 · 设备读取',
  'tool.other': '工具 · 其他',
}

export const stageLabel = stage => Object.hasOwn(stages, stage) ? stages[stage] : stage
