import React, { useState } from 'react'
import {
  Activity, AlarmClock, ArrowRight, BookOpen, Bot, Brain, Cable, CalendarDays,
  CheckCircle2, CircleAlert, ClipboardCheck, Cloud, Coins, Cpu, Database, Inbox,
  ListChecks, Mail, MessagesSquare, Monitor, Play, Route, Server, ShieldCheck,
  SlidersHorizontal, Smartphone, Workflow, Wrench, X,
} from 'lucide-react'
import { callStatus, callTokens, count, elapsed, modelHopStatus, stageLabel, usageLabel } from './traceUsage'
import { decisionEffect, decisionLabel, eventLabel, eventFailed, timeline, taskStatus } from './traceActivity'
import './TraceMap.css'

// Only explicit stages or trace-level records can highlight nodes. A model
// attempt does not identify the client, connector or individual network hops.
const nodes = {
  ios: [Smartphone, 'iOS', '今日 · 对话 · 进展', 'App 直接调用 Webchat API。听写、Siri 快捷指令和小组件由设备处理。'],
  web: [Monitor, 'Web Chat', '网页对话', '浏览器通过同源 API 发起对话。网页和 iOS 共用 Webchat 服务，链路没有单独记录客户端来源。'],
  edge: [Cloud, 'Cloudflare', 'Worker · Tunnel', 'Worker 提供静态页面，校验 API 路径和请求方法，经 Tunnel 转发到源站。'],
  api: [Server, 'Webchat', 'Go 服务', 'Oracle Cloud 上的 Webchat 服务记录对话、任务操作和定时问答。这里显示整条链路的状态与总耗时。'],

  identity: [ShieldCheck, '身份与准入', '会话 · 参数 · 并发', '校验登录会话与请求参数，并限制账号和服务的并发量。登录与 Google 连接器授权分开管理。', ['session','validate','admission']],
  policy: [SlidersHorizontal, '权限策略', '允许 · 拒绝 · 审批', '检查聊天回复和会话任务的访问权限。需要逐次审批时，批准只对指定任务有效。', ['policy']],
  context: [MessagesSquare, '会话上下文', '加载 · 整理 · 保存', '准备当前账号的会话历史与背景摘要，完成后按对话版本保存本轮问答。', ['history','context','commit']],
  memory: [Brain, '长期记忆', '按账号读写', '从当前账号的记忆中选择相关内容。明确要求记住时，可直接保存并回复，无需调用模型。', ['memory','memory.remember']],
  tools: [Wrench, '工具循环', '多轮调用', '模型可多轮请求工具并读取结果。进入工具循环并不能证明调用了某个具体工具。', ['tools.loop','tools.calendar_retry','tool.other','tool.memory_search','tool.conversation_search','tool.device']],
  executor: [Play, '会话任务', '生成 · 核验 · 补偿', '导出对话或提取待办时，任务执行器生成并核验结果。核验失败时可清理草稿。', ['task.render','task.verify','task.compensate']],

  router: [Route, '模型路由', '选择 · 预算 · 回退', '模型推理阶段包含路由、模型调用和可能的工具循环或回退。每次尝试的分段结果见模型调用明细。', ['ollama.chat']],
  tunnel: [Cable, '中继连接', 'SSH 反向转发', '从 Webchat 发送请求到收到中继响应，耗时可能包含等待 Ollama 的时间。连接失败时只能定位到 Webchat 至中继的路径。'],
  relay: [Cpu, 'Mac 模型中继', 'webchat-model', '中继校验模型名称和请求格式，再转发给本机 Ollama。中继拒绝请求时，模型可能尚未收到请求。'],
  ollama: [Bot, 'Ollama', '本机推理', '从中继向 Ollama 发起请求到转发完成。HTTP 状态和流结束状态来自各次模型调用。'],

  device: [Smartphone, 'iOS 设备工具', 'SSE 请求与回传', '服务端通过 SSE 请求系统日历、提醒事项或健康数据，App 经授权后回传结果。健康数据需逐次确认。这里只记录往返状态，不记录工具名称或返回内容。', ['device.roundtrip','tool.device_events']],
  email: [Mail, 'Gmail', '按邮箱授权', '网页和 iOS 对话可按授权搜索、读取邮件。Agent 提议发信或修改标签时，需要管理权限和用户确认。', ['tool.gmail_search','tool.gmail_read','tool.gmail_digest','tool.google_accounts']],
  calendar: [CalendarDays, 'Google 日历', '单独授权', '授权后可查询相应账号的主日历。Agent 提议新建日程时，需要管理权限和用户确认。', ['tool.google_calendar']],
  actions: [ListChecks, '待确认操作', '预览 · 批准 · 取消', 'Agent 先保存操作提案，由用户在 App 内批准后执行。可为指定账号配置 Bark 待确认提醒。'],
  knowledge: [BookOpen, '资料库', '导入 · 检索', '按账号检索已保存的文本和 Markdown 资料。资料问答只开放资料检索工具。', ['tool.knowledge_search']],
  database: [Database, 'PostgreSQL', '账号隔离 · 加密', 'Webchat 使用独立数据库和行级隔离。对话内容、长期记忆、资料和连接令牌加密保存。'],

  schedule: [AlarmClock, '定时任务', '提醒 · 问答', '服务端按计划交付提醒或执行已委托的问答。定时问答复用对话流程，App 离线时也能运行。', ['tool.schedule_list','tool.schedule_create']],
  digest: [Mail, '邮件日报', '按邮箱启停', '按已开启的邮箱汇总过去一天的收件箱，写入历史对话，不触发 Bark 推送。'],
  workflow: [Workflow, '后台工作流', '暂停 · 恢复', '后台工作流按步骤生成简报和报告，保存执行进度，支持暂停、恢复和重试。', ['task.plan','task.create']],
  feed: [Inbox, '今日与进展', '交付 · 目标 · 建议', '「今日」汇总待确认操作、日报、定时交付和报告。「进展」可跟踪目标、定时任务和工作流。', ['suggestions']],

  trace: [Activity, '链路记录', 'Trace', '按服务端记录展示阶段与时间。切换到执行时间线可查看发生顺序和嵌套关系。'],
  cost: [Coins, '模型用量', 'Token', '用量合计包含回退前后的调用。预算拦截不消耗 Token，失败尝试的估算量可能与实际消耗不同。'],
  eval: [ClipboardCheck, '离线评测', 'Eval', '评测独立运行，不计入当前链路。'],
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
  const pathKeys = { tunnel: 'link', relay: 'relay', ollama: 'ollama' }
  const hops = key => calls.flatMap((call, index) => {
    const hop = call.model_path?.[pathKeys[key]]
    return hop ? [{ hop, index }] : []
  })
  function state(key) {
    if (pathKeys[key]) {
      const observed = hops(key)
      if (observed.some(({ hop }) => hop.code !== 'ok')) return 'fail'
      return observed.length ? 'hit' : 'idle'
    }
    const parts = entries(key)
    if (key === 'executor' && (parts.length || events.length)) {
      return trace.task_status === 'failed' || events.some(e => e.kind === 'compensation_failed') ||
        (trace.task_status !== 'completed' && parts.some(s => !s.ok)) ? 'fail' : 'hit'
    }
    if (key === 'router' && !parts.length && calls.length) return calls.at(-1).ok ? 'hit' : 'fail'
    if (key === 'schedule' && trace.entry === 'scheduled_prompt') return trace.status >= 400 ? 'fail' : 'hit'
    if (parts.some(s => !s.ok) || (key === 'api' && (trace.status >= 400 || !!trace.stream_error))) return 'fail'
    if (parts.length || key === 'api' || key === 'trace') return 'hit'
    if (key === 'cost' && usage.total != null) return 'hit'
    return 'idle'
  }
  function metric(key) {
    const parts = entries(key)
    if (key === 'policy' && decisions.length) return decisions.length === 1 ? decisionEffect(decisions[0]) : decisions.length + ' 次决策'
    if (key === 'executor' && events.length && trace.task_status) return taskStatus(trace)
    if (key === 'trace') return spans.length + ' 阶段'
    if (key === 'api' && trace.status) return elapsed(trace.duration_us)
    if (key === 'cost') return usage.total == null ? '未记录' : count(usage.total) + ' Token'
    if (pathKeys[key]) {
      const observed = hops(key)
      if (observed.length === 1) return elapsed(observed[0].hop.duration_us)
      if (observed.length > 1) return observed.length + ' 次'
    }
    if (key === 'router' && !parts.length && calls.length) return usage.calls.length ? usage.calls.length + ' 次调用' : '预算拦截'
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
      <span className="tm-name">{title}{value ? <b>{value}</b> : <small>{name}</small>}</span>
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
        <span>{stageLabel(s.stage)} · {s.ok ? '成功' : '失败'}</span>
        <span>+{elapsed(s.offset_us)} · {elapsed(s.duration_us)}</span>
      </div>)}
      {key === 'router' && calls.map((c,i) => <div key={'c'+i} className={c.ok ? '' : 'tr-failed'}>
        <span>{c.tier === 'fast' ? '快速模型' : '主模型'}{c.fallback && ' · 回退'} · {callStatus(c)}</span>
        {c.failure !== 'budget' && <span>{c.estimated && '约 '}{count(callTokens(c))} Token</span>}
      </div>)}
      {pathKeys[key] && hops(key).map(({ hop, index }) => <div key={index} className={hop.code === 'ok' ? '' : 'tr-failed'}>
        <span>第 {index + 1} 次 · {modelHopStatus(hop)}</span>
        <span>{elapsed(hop.duration_us)}</span>
      </div>)}
      {key === 'cost' && <p>{usageLabel(usage)} · {usage.total == null ? '—' : '输入 '+count(usage.input)+' + 输出 '+count(usage.output)+' = '+count(usage.total)+' Token'}</p>}
    </div>
  }
  // A nested list represents peers that share one incoming/outgoing arrow.
  function group(title, columns, layout = 'grid') {
    return <section className="tm-group" aria-label={title}>
      <h2>{title}</h2>
      <div className={'tm-' + layout}>
        {columns.map((column, i) => <React.Fragment key={i}>
          {layout === 'flow' && i > 0 && <ArrowRight className="tm-arrow" size={16} aria-hidden/>}
          {Array.isArray(column)
            ? <div className={'tm-peers tm-cols-' + column.length}>{column.map(node)}</div>
            : node(column)}
        </React.Fragment>)}
      </div>
      {info(columns.flat())}
    </section>
  }
  return <section className="tm" aria-label="Personal Agent 架构图">
    <div className="tm-key"><span>已记录</span><span>失败</span><span>无记录</span></div>
    <div className="tm-canvas">
      {group('客户端接入', [['ios','web'],'edge','api'], 'flow')}
      {group('Webchat 运行时 · Oracle Cloud', ['identity','policy','context','memory','tools','executor'])}
      {group('模型调用', ['router','tunnel','relay','ollama'], 'flow')}
      {group('工具与数据', ['device','email','calendar','actions','knowledge','database'])}
      {group('后台与交付', [['schedule','digest','workflow'],'feed'], 'flow')}
      {group('记录与评测', ['trace','cost','eval'])}
    </div>
    <p className="tr-note">箭头表示调用或交付方向，灰色表示本次没有单独记录。点选节点可查看详情。阶段可能嵌套，耗时不能直接相加。CLI、微信和 Telegram 独立运行，链路不在此展示。</p>
  </section>
}
