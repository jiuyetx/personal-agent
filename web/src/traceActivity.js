// Keep labels local. Only the Web Chat contract is accepted, never free-form
// provider errors, prompts, task inputs, or names from a personal tool catalog.
const tools = {
  'chat.reply': '聊天回复',
  'conversation.export': '导出对话',
  'conversation.checklist': '提取待办',
}
const effects = { allow: '允许', deny: '拒绝', require_approval: '需审批' }
const reasons = {
  identity: '身份不匹配', unknown_tool: '未知工具', access: '不符合访问限制',
  disabled: '未授权', approval_required: '须逐次确认', approved: '审批通过',
  read: '允许读取', explicit: '用户明确发起',
}
const actions = {
  grant: '开启授权', revoke: '撤销授权', delete: '删除任务', create: '创建任务',
  approve: '批准执行', reject: '拒绝执行', cancel: '取消任务', retry: '重试任务',
}
const statuses = {
  pending: '待审批', completed: '任务完成', failed: '任务失败', cancelled: '已取消',
  rejected: '已拒绝', expired: '审批已过期', stale: '对话版本已变更',
}
const events = {
  claim: '领取步骤', finish: '步骤结束', retry: '重试', timeout: '超时', pause: '暂停',
  resume: '恢复', cancel: '取消', expire: '过期', compensate: '执行补偿',
  compensated: '补偿完成', compensation_failed: '补偿失败',
}
const results = {
  ok: '成功', unchanged: '无变化', unavailable: '服务不可用', timeout: '超时',
  invalid: '校验未通过', no_data: '无可用数据', changed: '数据已变更',
}

const label = (map, key, fallback) => Object.hasOwn(map, key) ? map[key] : fallback
export const taskAction = row => label(actions, row.task_action, '任务操作')
export const taskStatus = row => label(statuses, row.task_status, '状态未知')
export const decisionEffect = d => label(effects, d.effect, '未知决策')
export const decisionLabel = d => label(tools, d.tool, '未知工具') + ' · ' + label(reasons, d.reason, '未记录原因')
export const isTask = row => !!(row.task_action || row.task_status || row.task_events?.length)
export const hasRetry = row => row.task_events?.some(e => e.kind === 'retry')
export const hasCompensation = row => row.task_events?.some(e =>
  e.compensating || ['compensate','compensated','compensation_failed'].includes(e.kind))
export const eventFailed = e => e.kind === 'compensation_failed' || e.kind === 'timeout' ||
  (!!e.code && !['ok','unchanged'].includes(e.code))

export function eventLabel(e) {
  return [
    e.step > 0 && '步骤 ' + e.step,
    e.compensating && e.kind === 'claim' ? '领取补偿步骤' : label(events, e.kind, '未知事件'),
    e.attempt > 0 && '第 ' + e.attempt + ' 次',
    e.code && label(results, e.code, '未知结果'),
  ].filter(Boolean).join(' · ')
}

export function outcome(row) {
  if (!row.status) return 'pending'
  if (row.status >= 400 || row.task_status === 'failed' || row.task_status === 'stale' || row.stream_error) return 'failed'
  if (row.task_status === 'pending') return 'approval'
  if (['rejected','cancelled','expired'].includes(row.task_status)) return 'closed'
  return 'ok'
}

// Policy evaluation is timed separately by the backend. Task events are
// lifecycle markers for spans already timed, so do not add their durations.
export function timeline(row) {
  const decisions = (row.policy_decisions ?? []).map(d => ({
    stage: 'policy', label: '策略 · ' + decisionEffect(d), ok: d.effect !== 'deny',
    offset_us: d.offset_us, duration_us: d.duration_us,
  }))
  return [...(row.spans ?? []), ...decisions].sort((a,b) => a.offset_us - b.offset_us)
}
