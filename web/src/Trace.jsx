import React, { useEffect, useRef, useState } from 'react'
import {
  Activity, ArrowLeft, ArrowRight, Check, CircleAlert, CircleCheck, Clock3,
  Copy, LogOut, RefreshCw, Search, X,
} from 'lucide-react'
import { request } from './api'
import './Trace.css'

const stages = {
  session: '身份校验',
  validate: '参数校验',
  admission: '并发检查',
  history: '会话准备',
  'ollama.chat': '模型推理',
  commit: '保存对话',
}
const validID = /^[0-9a-f]{32}$/
const formatTime = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit',
  minute: '2-digit', second: '2-digit', hourCycle: 'h23', timeZone: 'UTC',
})

function elapsed(us) {
  if (us < 1000) return us + ' μs'
  if (us < 1000000) return (us / 1000).toFixed(2) + ' ms'
  return (us / 1000000).toFixed(3) + ' s'
}

function outcome(status) {
  if (!status) return 'pending'
  return status >= 400 ? 'failed' : 'ok'
}

function Status({ status }) {
  const state = outcome(status)
  const Icon = { pending: Clock3, failed: CircleAlert, ok: CircleCheck }[state]
  return <span className={'tr-status tr-' + state}>
    <Icon size={14} aria-hidden />
    {status ? (state === 'ok' ? '成功 ' : '失败 ') + status : '未完成'}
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

function Detail({ trace }) {
  const { trace_id: id, start, duration_us: total, status } = trace
  const spans = trace.spans ?? []
  const failed = spans.find(span => !span.ok)
  return <article className="tr-detail" aria-label="链路详情">
    <div className="tr-pair">
      <time dateTime={start}>{formatTime.format(new Date(start))} UTC</time>
      <Status status={status} />
    </div>
    <TraceID id={id} />
    <div className="tr-summary">
      <div><span>总耗时</span><strong>{status ? elapsed(total) : '—'}</strong></div>
      <div><span>已记录阶段</span><strong>{spans.length}</strong></div>
      {failed && <div className="tr-failed"><span>失败阶段</span><strong>{stages[failed.stage] ?? failed.stage}</strong></div>}
    </div>
    {!status ? <p className="tr-note">暂时只有开始记录。请求仍在处理，或已中断。请稍后刷新。</p> :
      <div className="tr-waterfall">
        <h2>执行时间线</h2>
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
              <b>{stages[span.stage] ?? span.stage}{span.ok ? '' : ' · 失败'}</b>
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
    <p className="tr-note">仅记录阶段、计时与执行结果，不含对话正文或用户身份。</p>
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
  const [rows, setRows] = useState([])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  const [reload, setReload] = useState(0)
  const detail = useRef(null)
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
        const response = await request('/v1/traces' + (query ? '?id=' + query : ''), session, {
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
  }, [query, reload, session, onUnauthorized])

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

  const list = rows.filter(row => !filter || outcome(row.status) === filter)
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
              </select>}
            <span>近 7 天 · {query ? '' : '最近 '}{list.length} 条</span>
          </div>
          <div className="tr-list">
            {list.map(row => <button type="button" key={row.trace_id} aria-current={row === current}
              onClick={() => choose(row.trace_id)} title={row.trace_id}>
              <span className="tr-pair"><Status status={row.status} />
                <b>{row.status ? elapsed(row.duration_us) : '—'}</b>
              </span>
              <span className="tr-pair">
                <code>{row.trace_id.slice(0, 8)}…{row.trace_id.slice(-4)}</code>
                <time dateTime={row.start}>{formatTime.format(new Date(row.start)).slice(5)} UTC</time>
              </span>
            </button>)}
          </div>
        </section>
        <div className="tr-panel" ref={detail}>
          {current ? <Detail key={current.trace_id} trace={current} /> :
            <p className="tr-empty" role="status">{empty}</p>}
        </div>
      </div>
    </main>
  </div>
}
