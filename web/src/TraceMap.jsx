import React, { useState } from 'react'
import {
  Activity, AlarmClock, BookOpen, Bot, Brain, CalendarDays, CheckCircle2,
  CircleAlert, ClipboardCheck, CodeXml, Coins, Database, Files, GitBranch,
  Mail, MessagesSquare, MessageSquareText, Play, Route, ShieldCheck,
  SlidersHorizontal, Terminal, Wrench, X,
} from 'lucide-react'
import { callTokens, count, elapsed, stages, usageLabel } from './traceUsage'
import { decisionEffect, decisionLabel, eventLabel, eventFailed, timeline, taskStatus } from './traceActivity'
import './TraceMap.css'

// These are logical layers. Only recorded Web Chat operations
// can light a component. Architecture links are not parent/child spans.
const nodes = {
  cli: [Terminal, 'CLI', '命令行', '个人终端的链路保存在本机。'],
  wechat: [MessagesSquare, '微信', '个人私聊', '微信链路由个人服务独立保存。'],
  web: [MessageSquareText, 'Web Chat', '网页聊天', '当前记录来自 Web Chat。网页聊天与个人数据隔离。'],
  identity: [ShieldCheck, '身份与数据隔离', 'Identity & Isolation', '校验网页会话、请求来源、参数与并发限制。', ['session','validate','admission']],
  memory: [Brain, '长期记忆', 'Memory', '网页聊天不读取个人长期记忆。'],
  planner: [GitBranch, '任务规划', 'Planner', '网页聊天不调用个人任务规划器。'],
  context: [Database, '上下文管理', 'Context', '只准备当前会话的上下文，并在回答完成后保存这一轮对话。', ['history','commit']],
  policy: [SlidersHorizontal, '权限、审批与风险控制', 'Policy Engine', '按服务端策略判定本次操作是否获准，逐次审批仅对指定任务有效。', ['policy']],
  executor: [Play, '任务执行', 'Task Executor', '在当前用户的会话内生成并核验结果。补偿用于清理未通过核验的草稿。', ['task.render','task.verify','task.compensate']],
  registry: [Wrench, '工具注册', 'Tool Registry', '个人工具由独立的工具注册表管理，网页聊天没有调用权限。'],
  notes: [BookOpen, 'Obsidian', '', '个人知识库不向网页聊天开放。'],
  email: [Mail, 'Email', '', '网页聊天不能访问个人邮箱。'],
  calendar: [CalendarDays, 'Calendar', '', '网页聊天不能访问个人日历。'],
  github: [CodeXml, 'GitHub', '', 'GitHub 用于账号登录。登录不代表调用了仓库工具。'],
  files: [Files, 'Files', '', '网页聊天不能访问个人文件。'],
  events: [AlarmClock, '事件与主动服务', 'Event & Scheduler', '定时任务、监控和通知由个人服务处理。'],
  router: [Route, '模型路由', 'Model Router', '计时覆盖本次推理阶段，包括模型选择、调用及可能的回退。', ['ollama.chat']],
  eval: [ClipboardCheck, '评测', 'Eval', '离线评测独立运行。'],
  trace: [Activity, '链路', 'Trace', '按服务端记录显示阶段和时间。切换到执行时间线可以查看实际顺序。'],
  cost: [Coins, '用量', 'Cost', '用量合计包含回退前后的调用。预算拦截不消耗 Token，失败尝试的估算量可能与实际消耗不同。'],
}

function Fork({ n, active, failed, reverse }) {
  const at = i => (i + 0.5) * 100 / n
  const path = i => 'M50 0 V8 H' + at(i) + ' V17'
  return <svg className={'tm-fork' + (reverse ? ' tm-up' : '')} viewBox="0 0 100 17" preserveAspectRatio="none" aria-hidden>
    {Array.from({length:n}, (_,i) => <path key={i} d={path(i)} />)}
    {active >= 0 && <path className={failed ? 'tm-error-line' : 'tm-line'} d={path(active)} />}
  </svg>
}

export function Usage({ usage }) {
  const { input, output, total } = usage
  return <section className="tm-usage" aria-label="本次 Token 消耗">
    <div><span>本次消耗</span><strong>{count(total)} <small>Token</small></strong></div>
    <div className="tm-split">
      <div><span>输入 <b>{total == null ? '—' : count(input)}</b></span>
        <span>输出 <b>{total == null ? '—' : count(output)}</b></span></div>
      <div aria-hidden className="tm-bar">
        {total > 0 && <><i style={{flex:input}}/><i style={{flex:output}}/></>}
      </div>
    </div>
    <small>{usageLabel(usage)}</small>
  </section>
}

export default function TraceMap({ trace, usage }) {
  const [selected, select] = useState(null)
  const spans = timeline(trace)
  const decisions = trace.policy_decisions ?? []
  const events = trace.task_events ?? []
  const calls = trace.model_calls ?? []
  const entries = key => spans.filter(s => nodes[key][4]?.includes(s.stage))
  function state(key) {
    const parts = entries(key)
    if (key === 'executor' && (parts.length || events.length)) {
      return trace.task_status === 'failed' || events.some(e => e.kind === 'compensation_failed') ||
        (trace.task_status !== 'completed' && parts.some(s => !s.ok)) ? 'fail' : 'hit'
    }
    if (parts.some(s => !s.ok) || (key === 'web' && trace.status >= 400)) return 'fail'
    if (parts.length || key === 'web' || key === 'trace') return 'hit'
    if (key === 'cost' && usage.total != null) return 'hit'
    if (key === 'router' && calls.length) return calls.some(c => c.ok) ? 'hit' : 'fail'
    return 'idle'
  }
  function metric(key) {
    const parts = entries(key)
    if (key === 'policy' && decisions.length) return decisions.length === 1 ? decisionEffect(decisions[0]) : decisions.length + ' 次决策'
    if (key === 'executor' && events.length && trace.task_status) return taskStatus(trace)
    if (key === 'trace') return spans.length + ' 阶段'
    if (key === 'web' && trace.status) return elapsed(trace.duration_us)
    if (key === 'cost') return usage.total == null ? '未记录' : count(usage.total) + ' Token'
    if (key === 'router' && !parts.length && calls.length) return usage.calls.length + ' 次调用'
    if (parts.length) return elapsed(parts.reduce((sum,s) => sum+s.duration_us,0))
    return ''
  }
  function node(key) {
    const [Icon, title, name] = nodes[key]
    const status = state(key)
    const value = metric(key)
    const Status = status === 'fail' ? CircleAlert : CheckCircle2
    return <button type="button" key={key} data-node={key} data-state={status}
      aria-pressed={selected === key} onClick={() => select(selected === key ? null : key)}
      className="tm-node">
      <Icon className="tm-icon" size={16} aria-hidden/>
      <span className="tm-name">{title}{name && <small>{name}</small>}</span>
      {value && <b>{value}</b>}
      {status !== 'idle' && <Status size={12} className="tm-status" aria-label={status === 'fail' ? '失败' : '已记录'}/>}
    </button>
  }
  function info(keys) {
    if (!keys.includes(selected)) return null
    const key = selected
    const parts = entries(key)
    return <div className="tm-info" role="region" aria-label="节点详情">
      <button type="button" aria-label="收起节点详情" onClick={() => select(null)}><X size={15}/></button>
      <strong>{nodes[key][1]} · {{hit:'已记录',fail:'失败',idle:'本次无记录'}[state(key)]}</strong>
      <p>{nodes[key][3]}</p>
      {key === 'policy' && decisions.map((d,i) => <div key={i} className={d.effect === 'deny' ? 'tr-failed' : ''}>
        <span>{decisionLabel(d)} · {decisionEffect(d)}</span>
        <span>+{elapsed(d.offset_us)} · {elapsed(d.duration_us)}</span>
      </div>)}
      {key === 'executor' && events.filter(e => e.kind === 'retry' || e.compensating || e.kind === 'compensation_failed').map((e,i) =>
        <div key={'e'+i} className={eventFailed(e) ? 'tr-failed' : ''}>{eventLabel(e)}</div>)}
      {key !== 'policy' && parts.map((s,i) => <div key={i} className={s.ok ? '' : 'tr-failed'}>
        <span>{stages[s.stage]} · {s.ok ? '成功' : '失败'}</span>
        <span>+{elapsed(s.offset_us)} · {elapsed(s.duration_us)}</span>
      </div>)}
      {key === 'router' && calls.map((c,i) => <div key={'c'+i}>
        <span>{c.tier === 'fast' ? '快速模型' : '主模型'}{c.fallback && ' · 回退'}</span>
        <span>{c.failure === 'budget' ? '预算拦截' : (c.estimated ? '约 ' : '') + count(callTokens(c)) + ' Token'}</span>
      </div>)}
      {key === 'cost' && <p>{usageLabel(usage)} · {usage.total == null ? '—' : '输入 '+count(usage.input)+' + 输出 '+count(usage.output)+' = '+count(usage.total)+' Token'}</p>}
    </div>
  }
  function branch(keys) {
    const active = keys.findIndex(k => state(k) !== 'idle')
    return <>
      <Fork n={keys.length} active={active} failed={active >= 0 && state(keys[active]) === 'fail'}/>
      <div className={'tm-row tm-cols-'+keys.length}>{keys.map(node)}</div>
      {info(keys)}
      <Fork n={keys.length} active={active} failed={active >= 0 && state(keys[active]) === 'fail'} reverse/>
    </>
  }
  const single = key => <>{node(key)}{info([key])}</>
  return <section className="tm" aria-label="Personal Agent 架构图">
    <div className="tm-key"><span>已记录</span><span>失败</span><span>无记录</span></div>
    <div className="tm-canvas">
      <div className="tm-root"><Bot size={17} aria-hidden/>Personal Agent</div>
      {branch(['cli','wechat','web'])}
      {single('identity')}
      <i className={'tm-link' + (entries('context').length ? ' tm-active-link' : '')}/>
      <div className="tm-runtime">
        <div>Agent Runtime</div>
        {branch(['memory','planner','context'])}
      </div>
      {single('policy')}
      <i className={'tm-link' + (state('executor') !== 'idle' && state('policy') !== 'idle' ? ' tm-active-link' : '')}/>
      {single('executor')}
      <i className="tm-link"/>
      {single('registry')}
      {branch(['notes','email','calendar','github','files'])}
      {single('events')}
      <div className="tm-foundation">
        <div className="tm-row tm-cols-4">{['router','eval','trace','cost'].map(node)}</div>
        {info(['router','eval','trace','cost'])}
      </div>
    </div>
    <p className="tr-note">连线表示架构关系。点选节点查看本次记录，同一节点的耗时为所含阶段之和。网页端只展示 Web Chat 的脱敏链路。</p>
  </section>
}
