import { isTask } from './traceActivity.js'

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
  'ollama.chat': '模型推理',
  commit: '保存对话',
  'task.render': '生成结果',
  'task.verify': '核验结果',
  'task.compensate': '失败补偿',
}
