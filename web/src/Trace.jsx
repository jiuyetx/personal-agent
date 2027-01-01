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
import TraceDashboard from './TraceDashboard'
import TraceMap, { Usage } from './TraceMap'
import {
  VALID_TRACE_ID, WINDOWS, buildTraceListURL, buildTraceMetricsURL,
  buildTraceOwnersURL, callDecodeTokPerS, deriveErrorKind, entryLabel, errorKindLabel,
  formatBucketRange, formatTokPerS, reasonLabel, sortTraceRows, stageLabel,
  streamErrorLabel, streamLabel, tierLabel, traceTTFT,
} from './traceMetrics'
import { callStatus, callTokens, count, elapsed, modelHopLabels, modelHopStatus, usageFor, usageLabel } from './traceUsage'

const formatTime = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit',
  minute: '2-digit', second: '2-digit', hourCycle: 'h23', timeZone: 'UTC',
})

function Status({ row }) {
  const state = outcome(row)
  const Icon = { pending: Clock3, failed: CircleAlert, ok: CircleCheck, approval: Clock3, closed: X }[state]
  const result = row.task_status
    ? taskStatus(row)
    : row.stream_error
      ? '流式异常'
      : (state === 'ok' ? '成功' : '失败')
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
    return totals.length ? count(totals.reduce((a, b) => a + b)) : '—'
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
        <b>{tierLabel(call.tier)} · {reasonLabel(call.reason)}
          {call.fallback && ' · 回退'}</b>
        <span className={call.ok ? 'tr-ok' : 'tr-failed'}>{callStatus(call)}</span>
      </div>
      <div>+{elapsed(call.offset_us)} · 耗时 {elapsed(call.duration_us)}
        {call.ttft_us > 0 && ' · 首字 ' + elapsed(call.ttft_us)}</div>
      {call.failure !== 'budget' && <div>输入 {count(call.input_tokens)} / 输出 {count(call.output_tokens)} · 合计 {count(callTokens(call))} Token
        {call.estimated && '（估算）'} · {priced(call) ? '约 ¥' + call.cost_cny.toFixed(6) : '未计价'}</div>}
      {call.failure !== 'budget' && <div className="tr-call-breakdown">
        冷加载 {call.load_us > 0 ? elapsed(call.load_us) : '—'}
        {' · '}Prefill {call.prompt_eval_us > 0 ? elapsed(call.prompt_eval_us) : '—'}
        {' · '}解码 {call.eval_us > 0 ? elapsed(call.eval_us) : '—'}
        {' · '}解码吞吐 {formatTokPerS(callDecodeTokPerS(call))}
      </div>}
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
      {decisions.map((d, i) => <div className="tr-call" key={i}>
        <div className="tr-pair">
          <b>{decisionLabel(d)}</b>
          <span className={{ allow: 'tr-ok', deny: 'tr-failed', require_approval: 'tr-pending' }[d.effect]}>{decisionEffect(d)}</span>
        </div>
        +{elapsed(d.offset_us)} · 耗时 {elapsed(d.duration_us)}
      </div>)}
    </section>}
    {events.length > 0 && <section className="tr-calls" aria-label="任务执行记录">
      <h2>任务执行记录</h2>
      <ol className="tr-events">
        {events.map((e, i) => <li key={i} className={eventFailed(e) ? 'tr-failed' : ''}>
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
  const errKind = deriveErrorKind(trace)
  return <article className="tr-detail" aria-label="链路详情">
    <div className="tr-pair">
      <time dateTime={start}>{formatTime.format(new Date(start))} UTC</time>
      <Status row={trace} />
    </div>
    <TraceID key={id} id={id} />
    <div className="tr-summary">
      <div><span>总耗时</span><strong>{status ? elapsed(total) : '—'}</strong></div>
      <div><span>端到端首答</span><strong>{trace.first_answer_us > 0 ? elapsed(trace.first_answer_us) : '—'}</strong></div>
      <div><span>入口</span><strong>{entryLabel(trace.entry)}</strong></div>
      <div><span>传输</span><strong>{streamLabel(trace.stream)}</strong></div>
      <div><span>已记录阶段</span><strong>{spans.length}</strong></div>
      {trace.owner ? <div><span>用户</span><strong>{ownerLabel(owners, trace.owner)}</strong></div> : null}
      {errKind && <div className="tr-failed"><span>异常分类</span><strong>{errorKindLabel(errKind)}</strong></div>}
      {trace.stream_error && <div className="tr-failed"><span>流式异常</span><strong>{streamErrorLabel(trace.stream_error)}</strong></div>}
      {failed && <div className="tr-failed"><span>失败阶段</span><strong>{failed.label ?? stageLabel(failed.stage)}</strong></div>}
    </div>
    {isTask(trace) && <section className="tr-task" aria-label="任务操作">
      <b>{taskAction(trace)}</b>
      {trace.task_status && <span>{taskStatus(trace)}</span>}
      {hasRetry(trace) && <span>发生重试</span>}
      {hasCompensation(trace) && <span>发生补偿</span>}
    </section>}
    {(!isTask(trace) || trace.model_calls?.length > 0) && <Usage usage={usage} />}
    {!status && <p className="tr-note">暂时只有开始记录。请求仍在处理，或已中断。请稍后刷新。</p>}
    <div className="tm-switch" role="group" aria-label="链路视图">
      <button type="button" aria-pressed={view === 'map'} onClick={() => setView('map')}><Network size={15} />架构图</button>
      <button type="button" aria-pressed={view === 'time'} onClick={() => setView('time')}><ChartNoAxesGantt size={16} />执行时间线</button>
    </div>
    {view === 'map' ? <TraceMap key={'map-' + id} trace={trace} usage={usage} /> :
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
              <b>{span.label ?? stageLabel(span.stage)}{span.ok ? '' : ' · 失败'}</b>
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
  const [directTarget, setDirectTarget] = useState({ id: '', status: 'idle', trace: null })
  const [win, setWin] = useState('24h')
  const [entryFilter, setEntryFilter] = useState('')
  const [ownerFilter, setOwnerFilter] = useState('')
  const [filter, setFilter] = useState('')
  const [errorKind, setErrorKind] = useState('')
  const [stageFilter, setStageFilter] = useState('')
  const [bucket, setBucket] = useState(null)
  const [sort, setSort] = useState('recent')
  const [owners, setOwners] = useState([])
  const [rows, setRows] = useState([])
  const [metricsEntry, setMetricsEntry] = useState({ key: '', reqId: 0, data: null })
  const [metricsLoading, setMetricsLoading] = useState(true)
  const [metricsVersion, setMetricsVersion] = useState(0)
  const [metricsState, setMetricsState] = useState('loading') // loading | ready | unavailable
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  const [reload, setReload] = useState(0)
  const detail = useRef(null)
  const openTraceSeq = useRef(0)
  const openTraceAbort = useRef(null)
  const metricsReqSeq = useRef(0)
  const currentMetricsKey = `${win}|${ownerFilter}|${entryFilter}|${reload}|${metricsVersion}|${session?.session_id ?? ''}`
  const metrics = metricsEntry.data
  const metricsStale = metricsLoading || metricsEntry.key !== currentMetricsKey || metricsEntry.reqId !== metricsReqSeq.current

  useEffect(() => () => {
    openTraceAbort.current?.abort()
  }, [])

  function cancelPendingOpen() {
    openTraceAbort.current?.abort()
    openTraceAbort.current = null
    openTraceSeq.current += 1
  }

  useEffect(() => {
    const control = new AbortController()
    request(buildTraceOwnersURL({ window: win }), session, { signal: control.signal })
      .then(r => r.headers.get('content-type')?.includes('application/json') ? r.json() : [])
      .then(data => { if (Array.isArray(data) && !control.signal.aborted) setOwners(data) })
      .catch(() => {})
    return () => control.abort()
  }, [session, win, reload])

  useEffect(() => {
    const control = new AbortController()
    const seq = ++metricsReqSeq.current
    const key = currentMetricsKey
    setMetricsLoading(true)
    async function loadMetrics() {
      try {
        const response = await request(buildTraceMetricsURL({ window: win, owner: ownerFilter, entry: entryFilter }), session, {
          referrerPolicy: 'no-referrer', signal: control.signal,
        })
        if (!response.headers.get('content-type')?.includes('application/json')) {
          if (!control.signal.aborted && metricsReqSeq.current === seq) {
            setMetricsEntry({ key, reqId: seq, data: null })
            setMetricsLoading(false)
            setMetricsState('unavailable')
          }
          return
        }
        const data = await response.json()
        if (!data || !data.meta || !data.overview) {
          if (!control.signal.aborted && metricsReqSeq.current === seq) {
            setMetricsEntry({ key, reqId: seq, data: null })
            setMetricsLoading(false)
            setMetricsState('unavailable')
          }
          return
        }
        if (!control.signal.aborted && metricsReqSeq.current === seq) {
          setMetricsEntry({ key, reqId: seq, data })
          setMetricsLoading(false)
          setMetricsState('ready')
          setBucket(prev => {
            if (!prev) return null
            const exists = Array.isArray(data.buckets) && data.buckets.some(b => b.start === prev.start && b.end === prev.end)
            return exists ? prev : null
          })
        }
      } catch (err) {
        if (control.signal.aborted || metricsReqSeq.current !== seq) return
        if (err.status === 401) {
          onUnauthorized()
          return
        }
        setMetricsEntry({ key, reqId: seq, data: null })
        setMetricsLoading(false)
        setMetricsState('unavailable')
      }
    }
    loadMetrics()
    return () => control.abort()
  }, [currentMetricsKey, win, ownerFilter, entryFilter, reload, session, onUnauthorized])

  useEffect(() => {
    if (query && !VALID_TRACE_ID.test(query)) {
      setBusy(false)
      setError('Trace ID 应为 32 位十六进制字符。')
      return
    }
    const control = new AbortController()
    async function refresh() {
      setBusy(true)
      setError('')
      try {
        const url = buildTraceListURL({
          query, window: win, owner: ownerFilter, entry: entryFilter,
          filter, errorKind, stage: stageFilter, bucket, sort,
        })
        const response = await request(url, session, {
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
  }, [query, win, ownerFilter, entryFilter, filter, errorKind, stageFilter, bucket, sort, reload, session, onUnauthorized])

  function resetSelection(clearURL = true) {
    cancelPendingOpen()
    setDirectTarget({ id: '', status: 'idle', trace: null })
    setSelected('')
    if (clearURL) window.history.replaceState(null, '', '/trace')
  }

  function search(id) {
    cancelPendingOpen()
    const clean = id.trim().toLowerCase()
    setSelected(clean)
    setDirectTarget({ id: '', status: 'idle', trace: null })
    setFilter('')
    setErrorKind('')
    setStageFilter('')
    setBucket(null)
    setInput(clean)
    setRows([])
    setQuery(clean)
    setReload(value => value + 1)
    window.history.replaceState(null, '', clean && VALID_TRACE_ID.test(clean) ? '/trace?id=' + clean : '/trace')
  }

  function changeWindow(nextWin) {
    resetSelection(true)
    setWin(nextWin)
    setMetricsVersion(v => v + 1)
    setBucket(null)
    if (query) {
      setQuery('')
      setInput('')
    }
  }

  function changeEntry(nextEntry) {
    resetSelection(true)
    setEntryFilter(nextEntry)
    setMetricsVersion(v => v + 1)
    setBucket(null)
    if (query) {
      setQuery('')
      setInput('')
    }
  }

  function changeOwner(nextOwner) {
    resetSelection(true)
    setOwnerFilter(nextOwner)
    setMetricsVersion(v => v + 1)
    setBucket(null)
    if (query) {
      setQuery('')
      setInput('')
    }
  }

  function filterByStatus(value) {
    resetSelection(true)
    setFilter(value)
  }

  function choose(id) {
    cancelPendingOpen()
    setDirectTarget({ id: '', status: 'idle', trace: null })
    setSelected(id)
    window.history.replaceState(null, '', '/trace?id=' + id)
    if (window.matchMedia('(max-width: 800px)').matches) {
      detail.current?.scrollIntoView({ block: 'start' })
    }
  }

  function clearDrilldowns() {
    resetSelection(true)
    setBucket(null)
    setErrorKind('')
    setStageFilter('')
  }

  const filteredRows = rows.filter(row => {
    if (query) return true
    if (entryFilter && (row.entry || 'unknown') !== entryFilter) return false
    if (errorKind && deriveErrorKind(row) !== errorKind) return false
    if (stageFilter) {
      const hasStage = stageFilter === 'policy'
        ? (row.policy_decisions?.length ?? 0) > 0
        : (row.spans?.some(s => s.stage === stageFilter) ?? false)
      if (!hasStage) return false
    }
    if (filter === 'fallback') return row.model_calls?.some(call => call.fallback)
    if (filter === 'budget') return row.model_calls?.some(call => call.failure === 'budget') || deriveErrorKind(row) === 'budget'
    if (filter === 'task') return isTask(row)
    if (filter === 'denied') return row.policy_decisions?.some(d => d.effect === 'deny') || deriveErrorKind(row) === 'policy_denied'
    if (filter === 'retry') return hasRetry(row)
    if (filter === 'compensation') return hasCompensation(row)
    if (filter === 'slow') return row.status > 0 && row.duration_us >= 5000000
    return !filter || outcome(row) === filter
  })

  const list = sort === 'recent' ? filteredRows : sortTraceRows(filteredRows, sort)

  // Keep URL ?id= and selected trace synchronized when list updates remove an old selection.
  useEffect(() => {
    if (busy || query || !selected || directTarget.status !== 'idle') return
    if (!list.some(r => r.trace_id === selected)) {
      setSelected('')
      window.history.replaceState(null, '', '/trace')
    }
  }, [busy, query, selected, directTarget.status, list])

  async function openTraceByID(id) {
    if (metricsStale) return
    cancelPendingOpen()
    const seq = openTraceSeq.current
    setSelected(id)
    window.history.replaceState(null, '', '/trace?id=' + id)
    const hit = list.find(r => r.trace_id === id) ?? rows.find(r => r.trace_id === id)
    if (hit) {
      setDirectTarget({ id, status: 'ready', trace: hit })
      detail.current?.scrollIntoView({ block: 'start' })
      return
    }
    setDirectTarget({ id, status: 'loading', trace: null })
    const control = new AbortController()
    openTraceAbort.current = control
    try {
      const response = await request('/v1/traces?id=' + id, session, {
        referrerPolicy: 'no-referrer', signal: control.signal,
      })
      const data = await response.json()
      if (control.signal.aborted || openTraceSeq.current !== seq) return
      if (Array.isArray(data) && data[0]) {
        setDirectTarget({ id, status: 'ready', trace: data[0] })
        detail.current?.scrollIntoView({ block: 'start' })
      } else {
        setDirectTarget({ id, status: 'not_found', trace: null })
      }
    } catch (err) {
      if (control.signal.aborted || openTraceSeq.current !== seq) return
      if (err?.status === 401) {
        onUnauthorized()
        return
      }
      setDirectTarget({ id, status: 'error', trace: null })
    }
  }

  const directActive = !!(directTarget.id && directTarget.id === selected && directTarget.status !== 'idle')
  const current = directActive
    ? (directTarget.status === 'ready' ? directTarget.trace : null)
    : (list.find(row => row.trace_id === selected) ?? list[0])
  const detailEmpty = directActive
    ? ({
      loading: '正在读取该链路详情…',
      not_found: '近 7 天未找到该链路记录。',
      error: '未能读取该链路详情，请稍后重试。',
    })[directTarget.status] ?? '暂无符合条件的链路。'
    : (error || (busy ? '正在读取链路…' : query ? '近 7 天没有这条记录。' : '暂无符合条件的链路。'))
  const hasDrilldown = !!(bucket || errorKind || stageFilter)

  return <div className="trace-view">
    <header className="tr-nav">
      <a href="/chat" aria-label="Personal Agent 聊天"><img src="/mark.svg" width="30" height="30" alt="" />Personal Agent</a>
      <a href="/chat"><ArrowLeft size={16} />返回聊天</a>
      <button type="button" onClick={onLogout} title="退出登录" aria-label="退出登录"><LogOut size={17} /></button>
    </header>
    <main>
      <div className="tr-heading">
        <h1><Activity aria-hidden size={24} />聊天链路监控</h1>
        <div className="tr-controls">
          <div className="tr-seg" role="group" aria-label="时间窗口">
            {WINDOWS.map(item => (
              <button
                key={item.value}
                type="button"
                aria-pressed={win === item.value}
                onClick={() => changeWindow(item.value)}
              >
                {item.label}
              </button>
            ))}
          </div>
          <select aria-label="按入口筛选" value={entryFilter}
            onChange={e => changeEntry(e.target.value)}>
            <option value="">全部入口</option>
            <option value="chat">对话</option>
            <option value="scheduled_prompt">定时问答</option>
            <option value="task_action">任务操作</option>
            <option value="unknown">历史/未知</option>
          </select>
          {(owners.length > 0 || ownerFilter) && (
            <select aria-label="按用户筛选" value={ownerFilter}
              onChange={e => changeOwner(e.target.value)}>
              <option value="">全部用户</option>
              {ownerFilter && !owners.some(o => String(o.id) === String(ownerFilter)) && (
                <option value={ownerFilter}>#{ownerFilter}（当前筛选）</option>
              )}
              {owners.map(o => <option key={o.id} value={o.id}>
                {o.login ? '@' + o.login : '#' + o.id}（{o.traces}）
              </option>)}
            </select>
          )}
          <button type="button" className="tr-refresh" onClick={() => setReload(value => value + 1)} disabled={busy}>
            <RefreshCw size={15} />{busy ? '加载中' : '刷新'}
          </button>
        </div>
      </div>

      {metricsState === 'ready' && metrics && (
        <TraceDashboard
          metrics={metrics}
          stale={metricsStale}
          activeBucket={bucket}
          activeErrorKind={errorKind}
          activeStage={stageFilter}
          onSelectBucket={next => {
            if (metricsStale) return
            resetSelection(true)
            setBucket(next)
            setQuery('')
            setInput('')
          }}
          onSelectErrorKind={next => {
            if (metricsStale) return
            resetSelection(true)
            setErrorKind(next)
            setQuery('')
            setInput('')
          }}
          onSelectStage={next => {
            if (metricsStale) return
            resetSelection(true)
            setStageFilter(next)
            setQuery('')
            setInput('')
          }}
          onOpenTrace={openTraceByID}
        />
      )}

      {metricsState === 'unavailable' && (
        <>
          {rows.length > 0 && <p className="tr-degraded" role="status">全窗口聚合接口暂不可用，当前降级展示列表统计。</p>}
          {list.length > 0 && <Metrics rows={list} />}
        </>
      )}

      {hasDrilldown && !query && (
        <div className="tr-chips" aria-label="当前下钻筛选">
          <span>列表已下钻：</span>
          {bucket && (
            <button type="button" className="tr-chip" onClick={() => { resetSelection(true); setBucket(null) }}>
              时段 {formatBucketRange(bucket.start, bucket.end, metrics?.meta?.bucket_seconds ?? 3600)}
              <X size={13} aria-hidden />
            </button>
          )}
          {errorKind && (
            <button type="button" className="tr-chip" onClick={() => { resetSelection(true); setErrorKind('') }}>
              异常 {errorKindLabel(errorKind)}
              <X size={13} aria-hidden />
            </button>
          )}
          {stageFilter && (
            <button type="button" className="tr-chip" onClick={() => { resetSelection(true); setStageFilter('') }}>
              阶段 {stageLabel(stageFilter)}
              <X size={13} aria-hidden />
            </button>
          )}
          <button type="button" className="tr-clear-all" onClick={clearDrilldowns}>清除全部</button>
        </div>
      )}

      <div className="tr-layout">
        <section className="tr-browser" aria-label="聊天链路列表" aria-busy={busy}>
          <form onSubmit={e => { e.preventDefault(); search(input) }}>
            <Search size={16} aria-hidden />
            <input value={input} onChange={e => setInput(e.target.value)} placeholder="搜索完整 Trace ID"
              autoComplete="off" spellCheck="false" aria-label="搜索完整 Trace ID" />
            {(input || query) && <button type="button" aria-label="清空搜索" onClick={() => search('')}><X size={15} /></button>}
            <button type="submit" aria-label="搜索" title="搜索"><ArrowRight size={16} /></button>
          </form>
          <div className="tr-pair tr-filters">
            {query ? <button type="button" onClick={() => search('')}><ArrowLeft size={14} />返回列表</button> :
              <select aria-label="筛选链路状态" value={filter} onChange={e => filterByStatus(e.target.value)}>
                <option value="">全部状态</option>
                <option value="ok">成功</option>
                <option value="failed">失败</option>
                <option value="pending">未完成</option>
                <option value="slow">慢请求 (≥5s)</option>
                <option value="task">任务与授权</option>
                <option value="approval">待审批</option>
                <option value="closed">已关闭</option>
                <option value="denied">策略拒绝</option>
                <option value="retry">任务重试</option>
                <option value="compensation">任务补偿</option>
                <option value="fallback">发生回退</option>
                <option value="budget">预算拦截</option>
              </select>}
            {!query && (
              <select aria-label="排序方式" value={sort} onChange={e => setSort(e.target.value)}>
                <option value="recent">最近优先</option>
                <option value="slowest">最慢优先</option>
                <option value="ttft_desc">首字最慢</option>
              </select>
            )}
            <span>{query ? '精确查询' : list.length + ' 条'}</span>
          </div>
          <div className="tr-list">
            {list.map(row => {
              const usage = usageFor([row])
              const ttft = traceTTFT(row)
              const errKind = deriveErrorKind(row)
              return <button type="button" key={row.trace_id} aria-current={row.trace_id === current?.trace_id}
                onClick={() => choose(row.trace_id)} title={row.trace_id}>
                <span className="tr-pair"><Status row={row} />
                  <b>{row.status ? elapsed(row.duration_us) : '—'}</b>
                </span>
                <span className="tr-pair">
                  <code>{row.trace_id.slice(0, 8)}…{row.trace_id.slice(-4)}</code>
                  <time dateTime={row.start}>{formatTime.format(new Date(row.start)).slice(5)} UTC</time>
                </span>
                <span className="tr-list-meta">
                  {row.entry && <span className="tr-tag">{entryLabel(row.entry)}</span>}
                  {ttft && <span className="tr-tag">{ttft.source === 'first_answer' ? '首答 ' : 'TTFT '}{elapsed(ttft.value)}</span>}
                  {errKind && <span className="tr-tag tr-tag-err">{errorKindLabel(errKind)}</span>}
                </span>
                <span className="tr-list-usage">{isTask(row) ?
                  [taskAction(row), hasRetry(row) && '重试记录', hasCompensation(row) && '补偿记录'].filter(Boolean).join(' · ') :
                  usage.total == null ? 'Token 未记录' : (usage.estimated ? '≈ ' : '') + count(usage.total) + ' Token'}</span>
                {row.owner ? <span className="tr-owner">{ownerLabel(owners, row.owner)}</span> : null}
              </button>
            })}
          </div>
        </section>
        <div className="tr-panel" ref={detail}>
          {current ? <Detail trace={current} owners={owners} /> :
            <p className="tr-empty" role="status">{detailEmpty}</p>}
        </div>
      </div>
    </main>
  </div>
}
