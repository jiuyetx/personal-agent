import React, { useEffect, useRef, useState } from 'react'
import {
  Activity, ArrowLeft, ArrowRight, Check, CircleAlert, CircleCheck, Clock3,
  Copy, LogOut, RefreshCw, Search, X, Network, ChartNoAxesGantt,
} from 'lucide-react'
import { request } from './api'
import {
  decisionEffect, decisionLabel, eventFailed, eventLabel, hasCompensation,
  hasRetry, isTask, outcome, taskAction, taskStatus, timeline,
} from './traceActivity'
import './Trace.css'
import TraceMap, { Usage } from './TraceMap'
import { callStatus, callTokens, count, elapsed, modelHopLabels, modelHopStatus, stages, usageFor, usageLabel } from './traceUsage'

const validID = /^[0-9a-f]{32}$/
const formatTime = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit',
  minute: '2-digit', second: '2-digit', hourCycle: 'h23', timeZone: 'UTC',
})

function Status({ row }) {
  const state = outcome(row)
  const Icon = { pending: Clock3, failed: CircleAlert, ok: CircleCheck, approval: Clock3, closed: X }[state]
  const result = row.task_status ? taskStatus(row) : (state === 'ok' ? '成功' : '失败')
  return <span className={'tr-status tr-' + state}>
    <Icon size={14} aria-hidden />
    {row.status ? result + ' · HTTP ' + row.status : '未完成'}
  </span>
}

function TraceID({ id }) {
  const [message, setMessage] = useState('')
  async function copy() {
    try {
      await navigator.clipboard.writeText(id)
      setMessage('已复制')
    } catch {
      setMessage('请手动复制')
    }
  }
  useEffect(() => {
    if (!message) return
    const timer = setTimeout(() => setMessage(''), 2500)
    return () => clearTimeout(timer)
  }, [message])
  return <div className="tr-id">
    <code>{id}</code>
    <button type="button" onClick={copy} title="复制 Trace ID" aria-label="复制 Trace ID">
      {message === '已复制' ? <Check size={15} /> : <Copy size={15} />}
    </button>
    <small role="status">{message}</small>
  </div>
}

const reasons = { short: '简短首问', complex: '复杂问题', context: '多轮上下文' }
const priced = call => Number.isFinite(call.cost_cny)
const sum = (calls, get) => calls.reduce((total, call) => total + get(call), 0)

function Metrics({ rows }) {
  const completed = rows.filter(row => row.status)
  const times = completed.map(row => row.duration_us).sort((a, b) => a - b)
  const percentile = p => times.length ? elapsed(times[Math.ceil(times.length * p / 100) - 1]) : '—'
  const success = completed.filter(row => outcome(row) === 'ok').length
  const failures = completed.filter(row => outcome(row) === 'failed').length
  const counted = success + failures
  const excluded = completed.length - counted
  const usage = usageFor(rows)
  const { calls } = usage
  const fast = calls.filter(call => call.tier === 'fast').length
  const known = calls.filter(priced)
  const tokensByTier = tier => {
    const totals = calls.filter(c => c.tier === tier).map(callTokens).filter(n => n != null)
    return totals.length ? count(totals.reduce((a,b) => a + b)) : '—'
  }
  return <section className="tr-metrics" aria-label="当前列表统计">
    <div><span>成功率 · 已完成 {counted} 条</span>
      <strong>{counted ? (100 * success / counted).toFixed(1) + '%' : '—'}</strong>
      <small>成功 {success} · 失败 {failures} · 未完成 {rows.length - times.length}</small>
      {excluded > 0 && <small className="tr-excluded">待审批或已关闭 {excluded} 条，未计入成功率</small>}</div>
    <div><span>端到端耗时 · P95</span><strong>{percentile(95)}</strong>
      <small>P50 {percentile(50)} · P99 {percentile(99)}</small></div>
    <div><span>模型调用 · 回退 {calls.filter(call => call.fallback).length} 次</span>
      <strong>{calls.length || '—'}</strong><small>快速 {fast} · 主模型 {calls.length - fast}</small></div>
    <div className="tr-total"><span>总消耗 · Token</span>
      <strong>{count(usage.total)}</strong>
      {usage.total != null && <small>输入 {count(usage.input)} · 输出 {count(usage.output)}</small>}
      <small>{usageLabel(usage)}</small></div>
    {known.length ? <div><span>已定价部分估算费用</span>
      <strong>¥{sum(known, c => c.cost_cny).toFixed(6)}</strong>
      <small>计价覆盖 {known.length} / {calls.length} 次</small></div> :
      <div><span>模型用量 · Token</span>
        <strong>{tokensByTier('fast')} / {tokensByTier('primary')}</strong>
        <small>快速 / 主模型 · 无可用价格</small></div>}
  </section>
}

function ModelCalls({ calls }) {
  if (!calls?.length) return null
  return <section className="tr-calls" aria-label="模型调用明细">
    <h2>模型调用明细</h2>
    {calls.map((call, index) => <div key={index} className="tr-call">
      <div className="tr-pair">
        <b>{call.tier === 'fast' ? '快速模型' : '主模型'} · {reasons[call.reason] ?? '默认路由'}
          {call.fallback && ' · 回退'}</b>
        <span className={call.ok ? 'tr-ok' : 'tr-failed'}>{callStatus(call)}</span>
      </div>
      <div>+{elapsed(call.offset_us)} · 耗时 {elapsed(call.duration_us)}
        {call.ttft_us > 0 && ' · 首字 ' + elapsed(call.ttft_us)}</div>
      {call.failure !== 'budget' && <div>输入 {count(call.input_tokens)} / 输出 {count(call.output_tokens)} · 合计 {count(callTokens(call))} Token
        {call.estimated && '（估算）'} · {priced(call) ? '约 ¥' + call.cost_cny.toFixed(6) : '未计价'}</div>}
      {call.model_path && <ul className="tr-model-path">
        {Object.entries(modelHopLabels).map(([key, name]) => {
          const hop = call.model_path[key]
          if (!hop) return null
          return <li key={key} className={hop.code === 'ok' ? 'tr-ok' : 'tr-failed'}>
            <span>{name} · {modelHopStatus(hop)}</span><span>{elapsed(hop.duration_us)}</span>
          </li>
        })}
      </ul>}
    </div>)}
  </section>
}

function ActivityLog({ trace }) {
  const decisions = trace.policy_decisions ?? []
  const events = trace.task_events ?? []
  return <>
    {decisions.length > 0 && <section className="tr-calls" aria-label="策略决策">
      <h2>策略决策</h2>
      {decisions.map((d,i) => <div className="tr-call" key={i}>
        <div className="tr-pair">
          <b>{decisionLabel(d)}</b>
          <span className={{allow:'tr-ok',deny:'tr-failed',require_approval:'tr-pending'}[d.effect]}>{decisionEffect(d)}</span>
        </div>
        +{elapsed(d.offset_us)} · 耗时 {elapsed(d.duration_us)}
      </div>)}
    </section>}
    {events.length > 0 && <section className="tr-calls" aria-label="任务执行记录">
      <h2>任务执行记录</h2>
      <ol className="tr-events">
        {events.map((e,i) => <li key={i} className={eventFailed(e) ? 'tr-failed' : ''}>
          <b>{eventLabel(e)}</b>
          <div>
            {e.at && <time dateTime={e.at}>{formatTime.format(new Date(e.at))} UTC</time>}
            {e.duration_us != null && <span>耗时 {elapsed(e.duration_us)}</span>}
          </div>
        </li>)}
      </ol>
    </section>}
  </>
}

function ownerLabel(owners, id) {
  if (!id) return ''
  const hit = owners.find(o => o.id === id)
  return hit?.login ? '@' + hit.login : '#' + id
}

function Detail({ trace, owners }) {
  const { trace_id: id, start, duration_us: total, status } = trace
  const [view, setView] = useState('map')
  const usage = usageFor([trace])
  const spans = timeline(trace)
  const failed = spans.find(span => !span.ok)
  return <article className="tr-detail" aria-label="链路详情">
    <div className="tr-pair">
      <time dateTime={start}>{formatTime.format(new Date(start))} UTC</time>
      <Status row={trace} />
    </div>
    <TraceID key={id} id={id} />
    <div className="tr-summary">
      <div><span>总耗时</span><strong>{status ? elapsed(total) : '—'}</strong></div>
      <div><span>已记录阶段</span><strong>{spans.length}</strong></div>
      {trace.owner ? <div><span>用户</span><strong>{ownerLabel(owners, trace.owner)}</strong></div> : null}
      {failed && <div className="tr-failed"><span>失败阶段</span><strong>{failed.label ?? stages[failed.stage] ?? failed.stage}</strong></div>}
    </div>
    {isTask(trace) && <section className="tr-task" aria-label="任务操作">
      <b>{taskAction(trace)}</b>
      {trace.task_status && <span>{taskStatus(trace)}</span>}
      {hasRetry(trace) && <span>发生重试</span>}
      {hasCompensation(trace) && <span>发生补偿</span>}
    </section>}
    {(!isTask(trace) || trace.model_calls?.length > 0) && <Usage usage={usage}/>}
    {!status && <p className="tr-note">暂时只有开始记录。请求仍在处理，或已中断。请稍后刷新。</p>}
    <div className="tm-switch" role="group" aria-label="链路视图">
      <button type="button" aria-pressed={view === 'map'} onClick={() => setView('map')}><Network size={15}/>架构图</button>
      <button type="button" aria-pressed={view === 'time'} onClick={() => setView('time')}><ChartNoAxesGantt size={16}/>执行时间线</button>
    </div>
    {view === 'map' ? <TraceMap key={'map-' + id} trace={trace} usage={usage}/> :
      <div className="tr-waterfall">
        {!spans.length && <p className="tr-note">暂无阶段记录</p>}
        <div className="tr-grid tr-axis">
          <span>阶段</span>
          <span className="tr-pair"><span>0</span><span>{elapsed(total)}</span></span>
          <span>耗时</span>
        </div>
        {spans.map((span, index) => {
          const offset = span.offset_us / Math.max(1, total) * 100
          const width = span.duration_us / Math.max(1, total) * 100
          return <div key={index} className={'tr-grid tr-stage' + (span.ok ? '' : ' tr-failed')}>
            <div>
              <b>{span.label ?? stages[span.stage] ?? span.stage}{span.ok ? '' : ' · 失败'}</b>
              <code>{span.stage}</code>
            </div>
            <svg aria-hidden width="100%" height="14">
              <rect x="0" width="100%" height="14" rx="3" fill="#edf0ec" />
              <rect x={offset + '%'} width={width + '%'} height="14" rx="3" fill="currentColor" />
              <line x1={Math.min(99, offset) + '%'} x2={Math.min(99, offset) + '%'} y1="1" y2="13" stroke="currentColor" strokeWidth="2" />
            </svg>
            <div><b>{elapsed(span.duration_us)}</b><small title="相对请求开始的时间">+{elapsed(span.offset_us)}</small></div>
          </div>
        })}
      </div>}
    <ActivityLog trace={trace} />
    <ModelCalls calls={trace.model_calls} />
    <p className="tr-note">仅展示脱敏后的阶段、决策与执行记录。旧记录可能缺少明细，费用以实际账单为准。</p>
  </article>
}

function readID() {
  return (new URLSearchParams(window.location.search).get('id') ?? '').trim().toLowerCase()
}

export default function Trace({ session, onLogout, onUnauthorized }) {
  const [query, setQuery] = useState(readID)
  const [input, setInput] = useState(query)
  const [selected, setSelected] = useState(query)
  const [filter, setFilter] = useState('')
  const [ownerFilter, setOwnerFilter] = useState('')
  const [owners, setOwners] = useState([])
  const [rows, setRows] = useState([])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  const [reload, setReload] = useState(0)
  const detail = useRef(null)
  useEffect(() => {
    const control = new AbortController()
    request('/v1/traces/owners', session, { signal: control.signal })
      .then(r => r.ok ? r.json() : [])
      .then(data => { if (Array.isArray(data) && !control.signal.aborted) setOwners(data) })
      .catch(() => {})
    return () => control.abort()
  }, [session])
  useEffect(() => {
    if (query && !validID.test(query)) {
      setBusy(false)
      setError('Trace ID 应为 32 位十六进制字符。')
      return
    }
    const control = new AbortController()
    async function refresh() {
      setBusy(true)
      setError('')
      try {
        const suffix = (query ? '?id=' + query : '') + (ownerFilter ? (query ? '&' : '?') + 'owner=' + ownerFilter : '')
        const response = await request('/v1/traces' + suffix, session, {
          referrerPolicy: 'no-referrer', signal: control.signal,
        })
        const data = (await response.json()) ?? []
        if (!Array.isArray(data)) throw new Error()
        if (!control.signal.aborted) setRows(data)
      } catch (err) {
        if (control.signal.aborted) return
        setRows([])
        if (err.status === 401) onUnauthorized()
        else setError(err.status === 403 ? '仅运维账号可查看链路。' : '未能读取链路记录，请稍后刷新。')
      } finally {
        if (!control.signal.aborted) setBusy(false)
      }
    }
    refresh()
    return () => control.abort()
  }, [query, ownerFilter, reload, session, onUnauthorized])

  function search(id) {
    setSelected(id)
    setFilter('')
    setInput(id)
    setRows([])
    setQuery(id)
    setReload(value => value + 1)
    window.history.replaceState(null, '', id && validID.test(id) ? '/trace?id=' + id : '/trace')
  }

  function filterByStatus(value) {
    setFilter(value)
    setSelected('')
    window.history.replaceState(null, '', '/trace')
  }

  function choose(id) {
    setSelected(id)
    window.history.replaceState(null, '', '/trace?id=' + id)
    if (window.matchMedia('(max-width: 800px)').matches) {
      detail.current?.scrollIntoView({ block: 'start' })
    }
  }

  const list = rows.filter(row => {
    if (filter === 'fallback') return row.model_calls?.some(call => call.fallback)
    if (filter === 'budget') return row.model_calls?.some(call => call.failure === 'budget')
    if (filter === 'task') return isTask(row)
    if (filter === 'denied') return row.policy_decisions?.some(d => d.effect === 'deny')
    if (filter === 'retry') return hasRetry(row)
    if (filter === 'compensation') return hasCompensation(row)
    return !filter || outcome(row) === filter
  })
  const current = list.find(row => row.trace_id === selected) ?? list[0]
  const empty = error || (busy ? '正在读取链路…' : query ? '近 7 天没有这条记录。' : '暂无符合条件的链路。')

  return <div className="trace-view">
    <header className="tr-nav">
      <a href="/chat" aria-label="Personal Agent 聊天"><img src="/mark.svg" width="30" height="30" alt="" />Personal Agent</a>
      <a href="/chat"><ArrowLeft size={16} />返回聊天</a>
      <button type="button" onClick={onLogout} title="退出登录" aria-label="退出登录"><LogOut size={17} /></button>
    </header>
    <main>
      <div className="tr-heading">
        <h1><Activity aria-hidden size={24} />聊天链路</h1>
        <button type="button" onClick={() => setReload(value => value + 1)} disabled={busy}>
          <RefreshCw size={15} />{busy ? '加载中' : '刷新'}
        </button>
      </div>
      {list.length > 0 && <Metrics rows={list} />}
      <div className="tr-layout">
        <section className="tr-browser" aria-label="聊天链路列表" aria-busy={busy}>
          <form onSubmit={e => { e.preventDefault(); search(input.trim().toLowerCase()) }}>
            <Search size={16} aria-hidden />
            <input value={input} onChange={e => setInput(e.target.value)} placeholder="搜索完整 Trace ID"
              autoComplete="off" spellCheck="false" aria-label="搜索完整 Trace ID" />
            {(input || query) && <button type="button" aria-label="清空搜索" onClick={() => search('')}><X size={15} /></button>}
            <button type="submit" aria-label="搜索" title="搜索"><ArrowRight size={16} /></button>
          </form>
          <div className="tr-pair tr-filters">
            {query ? <button type="button" onClick={() => search('')}><ArrowLeft size={14} />最近记录</button> :
              <select aria-label="筛选链路状态" value={filter} onChange={e => filterByStatus(e.target.value)}>
                <option value="">全部状态</option>
                <option value="ok">成功</option>
                <option value="failed">失败</option>
                <option value="pending">未完成</option>
                <option value="task">任务与授权</option>
                <option value="approval">待审批</option>
                <option value="closed">已关闭</option>
                <option value="denied">策略拒绝</option>
                <option value="retry">任务重试</option>
                <option value="compensation">任务补偿</option>
                <option value="fallback">发生回退</option>
                <option value="budget">预算拦截</option>
              </select>}
            {!query && owners.length > 0 &&
              <select aria-label="按用户筛选" value={ownerFilter}
                onChange={e => { setOwnerFilter(e.target.value); setSelected(''); setRows([]) }}>
                <option value="">全部用户</option>
                {owners.map(o => <option key={o.id} value={o.id}>
                  {o.login ? '@' + o.login : '#' + o.id}（{o.traces}）
                </option>)}
              </select>}
            <span>近 7 天 · {query ? '' : '最近 '}{list.length} 条</span>
          </div>
          <div className="tr-list">
            {list.map(row => {
              const usage = usageFor([row])
              return <button type="button" key={row.trace_id} aria-current={row === current}
                onClick={() => choose(row.trace_id)} title={row.trace_id}>
                <span className="tr-pair"><Status row={row} />
                  <b>{row.status ? elapsed(row.duration_us) : '—'}</b>
                </span>
                <span className="tr-pair">
                  <code>{row.trace_id.slice(0, 8)}…{row.trace_id.slice(-4)}</code>
                  <time dateTime={row.start}>{formatTime.format(new Date(row.start)).slice(5)} UTC</time>
                </span>
                <span className="tr-list-usage">{isTask(row) ?
                  [taskAction(row),hasRetry(row) && '重试记录',hasCompensation(row) && '补偿记录'].filter(Boolean).join(' · ') :
                  usage.total == null ? 'Token 未记录' : (usage.estimated ? '≈ ' : '') + count(usage.total) + ' Token'}</span>
                {row.owner ? <span className="tr-owner">{ownerLabel(owners, row.owner)}</span> : null}
              </button>
            })}
          </div>
        </section>
        <div className="tr-panel" ref={detail}>
          {current ? <Detail trace={current} owners={owners} /> :
            <p className="tr-empty" role="status">{empty}</p>}
        </div>
      </div>
    </main>
  </div>
}
