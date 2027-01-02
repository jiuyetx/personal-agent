import React, { lazy, Suspense, useState, useEffect, useRef, useCallback, useLayoutEffect } from 'react'
import {
  Activity, ArrowUp, Bell, Check, ChevronDown, ChevronRight,
  Clipboard, FilePenLine, FileText, Lightbulb, ListChecks, LoaderCircle,
  LogOut, RotateCcw, ShieldCheck, Square, X,
} from 'lucide-react'
import { request, streamChat, explain } from './api'
import { createFrameBatcher } from './frameBatch'
import ErrorBoundary from './ErrorBoundary'
import Message from './Message'

const Tasks = lazy(() => import('./Tasks'))
const Workflows = lazy(() => import('./Workflows'))
const ActionReview = lazy(() => import('./ActionReview'))

const suggestions = [
  [Lightbulb, '探索新知识', '用生活中的例子，帮我理解'],
  [FilePenLine, '润色文字', '请帮我润色下面这段话，让它更清晰自然。\n'],
  [ListChecks, '制定计划', '请帮我把下面的目标拆解成一周内可执行的计划。\n'],
]

const itemKey = item => item.kind + '-' + item.target + '-' + (item.turn?.revision ?? 0)
const chronological = (a, b) => (a.at - b.at) || String(a.target).localeCompare(String(b.target)) ||
  ((a.turn?.revision ?? 0) - (b.turn?.revision ?? 0)) || a.kind.localeCompare(b.kind)
const mergeItems = (base, extra) => {
  const byKey = new Map(base.map(item => [itemKey(item), item]))
  for (const item of extra) {
    const old = byKey.get(itemKey(item))
    byKey.set(itemKey(item), old?.trace && !item.trace ? {...item, trace: old.trace} : item)
  }
  return [...byKey.values()].sort(chronological)
}
const dayOf = at => new Date(at / 1000).toDateString()

function timeOf(at) {
  return new Date(at / 1000).toLocaleString('zh-CN', {
    month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit', hour12:false,
  })
}

function Copy({ text, children }) {
  const [state, setState] = useState('')
  useEffect(() => {
    if (!state) return
    const timer = setTimeout(() => setState(''), 1800)
    return () => clearTimeout(timer)
  }, [state])
  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      setState('已复制')
    } catch { setState('无法复制') }
  }
  return <button className="pa-copy" onClick={copy} title={text.length === 32 ? text : undefined}>
    {state === '已复制' ? <Check size={14}/> : <Clipboard size={14}/>}
    {state || children}
  </button>
}

function Replies({ item, selected, choose, refresh, dismiss, disabled }) {
  const turn = item.turn
  if (!turn?.suggestions?.length) return null
  return <div className="pa-replies" role="group" aria-label="建议回复">
    {turn.suggestions.map(({title, reason}, i) => {
      const picked = selected?.includes(i + 1) ?? false
      return <button key={title} disabled={disabled || !choose} aria-pressed={picked}
        onClick={() => choose(title, {revision: turn.revision, options: [i + 1]})}>
        <span>{title}{choose && i === 0 && reason && <small>{reason}</small>}</span>
        {picked && <Check size={20} aria-hidden="true"/>}
      </button>
    })}
    {(refresh || dismiss) && <div className="pa-reply-tools">
      {refresh && <button disabled={disabled} onClick={refresh}><RotateCcw size={13}/>换一批</button>}
      {dismiss && <button disabled={disabled} onClick={dismiss}>收起建议</button>}
    </div>}
  </div>
}

function advanceProgress(progress, status) {
  const { current, completed } = progress
  // Only a consecutive transition confirms the end of an observed step.
  // Neither a timer nor a gap is evidence that any work finished.
  if (!current || status.step !== current.step + 1) return {...progress, current:status}
  const previous = current.stage === 'received' ? '接收请求' :
    current.label === '正在创建定时任务' ? '尝试创建定时任务' : current.label.slice(2)
  return {...progress, current:status, completed:[...completed, previous].slice(-3)}
}

function Waiting({ progress }) {
  const [now, setNow] = useState(() => performance.now())
  useEffect(() => {
    const timer = setInterval(() => setNow(performance.now()), 1000)
    return () => clearInterval(timer)
  }, [])
  const seconds = Math.max(0, Math.floor((now - progress.started) / 1000))
  const planStep = progress.current?.plan_step
  const planTotal = progress.current?.plan_total
  return <div className="pa-progress">
    <div className="pa-thinking">
      <LoaderCircle aria-hidden="true" className="pa-spin" size={15}/>
      {planStep && planTotal ? <span className="pa-plan-step">步骤 {planStep}/{planTotal}</span> : null}
      <span role="status">{progress.current?.label ?? '等待回复'}</span>
      <span className="pa-elapsed">{seconds} 秒</span>
      {seconds > 15 && <span>仍在处理中</span>}
    </div>
    {progress.completed.length > 0 && <div>已完成步骤 · {progress.completed.join('、')}</div>}
  </div>
}

function Turn({ item, operator, retry, selected, choose, busy, tools }) {
  const turn = item.turn
  return (
    <article className="pa-turn">
      {turn.question && <div className="pa-question"><Message text={turn.question}/></div>}
      <section className="pa-answer">
        <img src="/mark.svg" width="28" height="28" alt="Personal Agent" />
        <div>
          <div className="pa-answer-text">
            {item.pending && item.progress ? <Waiting progress={item.progress}/> : <>
              {turn.answer && <Message text={turn.answer}/>}
              {item.pending && <span className="pa-cursor"/>}
            </>}
          </div>
          <Replies item={item} selected={selected} choose={choose} disabled={busy}
            refresh={tools?.refresh} dismiss={tools?.dismiss}/>
          {item.error && <p className="pa-error" role="alert">{item.error}</p>}
          {!item.pending && <div className="pa-actions">
            {turn.answer && <Copy text={turn.answer}>复制</Copy>}
            {item.trace && <Copy text={item.trace}>Trace ID · {item.trace.slice(0,8)}</Copy>}
            {operator && item.trace && <a href={'/trace?id=' + encodeURIComponent(item.trace)}><Activity size={14}/>查看链路</a>}
            {item.error && <button onClick={retry}><RotateCcw size={14}/>重新发送</button>}
            <time>{timeOf(item.at)}</time>
          </div>}
        </div>
      </section>
    </article>
  )
}

const followupIcon = update => update.outcome === 'completed' || update.outcome === 'executed' ? '✓' :
  update.outcome ? '!' : '✦'

function FollowupCard({ item, update, busy, choose, dismiss, openWorkflow, openAction, openTasks }) {
  const chosen = update.selected > 0 ? update.selected : (update.selected === -1 ? -1 : 0)
  const options = update.options || []
  const fresh = Date.now() - item.at / 1000 < 7 * 86400
  const active = chosen === 0 && fresh && options.length > 0
  return (
    <article className="pa-card pa-followup">
      <header>
        <span className="pa-card-icon" aria-hidden="true">{followupIcon(update)}</span>
        <strong>{update.title || 'Agent 的新进展'}</strong>
        {update.outcome && <time>{timeOf(item.at)}</time>}
      </header>
      {update.detail && <div className="pa-card-detail"><Message text={update.detail}/></div>}
      {options.length > 0 && <div className="pa-replies" role="group" aria-label="后续工作">
        {options.map((option, i) => {
          const n = i + 1
          const picked = chosen === n
          return <button key={option.label} disabled={busy || !active}
            aria-pressed={picked} onClick={() => choose(option.label, item.target, n)}>
            <span>{option.label}</span>
            {picked && <Check size={18} aria-hidden="true"/>}
          </button>
        })}
        {active && <div className="pa-reply-tools">
          <button disabled={busy} onClick={() => dismiss(item.target)}>暂时不用</button>
        </div>}
        {chosen === -1 && <p className="pa-card-note">已跳过</p>}
      </div>}
      {update.target_kind === 'workflow' && update.target &&
        <button className="pa-card-link" onClick={() => openWorkflow(update.target)}><ChevronRight size={14}/>查看任务详情</button>}
      {update.target_kind === 'schedule' &&
        <button className="pa-card-link" onClick={openTasks}><ChevronRight size={14}/>查看定时任务</button>}
      {update.target_kind === 'action' && update.target &&
        <button className="pa-card-link" onClick={() => openAction(update.target)}><ChevronRight size={14}/>查看操作详情</button>}
    </article>
  )
}

const cardStatus = state => ({
  pending:'需要你确认', executing:'进行中', active:'进行中', executed:'已完成',
  completed:'已完成', uncertain:'请核对执行结果', failed:'执行失败',
  paused:'已暂停', cancelled:'已取消', expired:'已过期',
}[state] || '查看详情')

const cardIcon = kind => kind === 'workflow' ? <FileText size={16}/> :
  kind === 'action' ? <ShieldCheck size={16}/> : <Bell size={16}/>

function Card({ item, open }) {
  return <button className="pa-card pa-tap" onClick={open}>
    <span className="pa-card-icon" aria-hidden="true">{cardIcon(item.kind)}</span>
    <span className="pa-card-body">
      <strong>{item.title || (item.kind === 'workflow' ? '后台报告' : '查看操作')}</strong>
      <small>{cardStatus(item.state)}</small>
    </span>
    <ChevronRight size={16} className="pa-card-chevron" aria-hidden="true"/>
  </button>
}

export default function Chat({ session, onLogout, onUnauthorized }) {
  const [items, setItems] = useState([])
  const [conversations, setConversations] = useState([])
  const [convId, setConvId] = useState('')
  const [revision, setRevision] = useState(0)
  const [before, setBefore] = useState(null)
  const [hasEarlier, setHasEarlier] = useState(false)
  const [after, setAfter] = useState(null)
  const [loaded, setLoaded] = useState(false)
  const [draft, setDraft] = useState('')
  const [phase, setPhase] = useState('')
  const [error, setError] = useState('')
  const [pendingTurn, setPendingTurn] = useState(null)
  const [tasksOpen, setTasksOpen] = useState(false)
  const [workflowsOpen, setWorkflowsOpen] = useState(false)
  const [reviewing, setReviewing] = useState('')
  const [jump, setJump] = useState(false)
  const [timelineError, setTimelineError] = useState('')
  const controller = useRef(null)
  const syncController = useRef(null)
  const deltaBatcher = useRef(null)
  const input = useRef(null)
  const log = useRef(null)
  const stick = useRef(true)
  const heightBefore = useRef(null)
  const afterRef = useRef(null)
  const busy = Boolean(phase)
  const streaming = phase === 'stream'
  const empty = loaded && !items.length && !pendingTurn && !busy
  const tooLong = new TextEncoder().encode(draft).length > 8192

  const choices = {}
  for (const item of items) {
    const choice = item.turn?.choice
    if (choice?.revision && choice.options) choices[item.target + '-' + choice.revision] = choice.options
  }

  const refreshList = useCallback(async signal => {
    try {
      const response = await request('/v1/conversations', session, {signal})
      const data = await response.json()
      if (!signal.aborted) setConversations(Array.isArray(data) ? data : [])
    } catch { /* task titles fall back to the conversation id */ }
  }, [session])

  const mergePage = useCallback(page => {
    setConvId(page.conversation_id)
    setRevision(page.revision)
    setItems(current => mergeItems(current, page.items))
    if (page.after) { setAfter(page.after); afterRef.current = page.after }
    return page
  }, [])

  const syncNewer = useCallback(async () => {
    if (syncController.current) return
    const ctrl = new AbortController()
    syncController.current = ctrl
    try {
      let cursor = afterRef.current
      let guard = 0
      while (cursor && guard++ < 10) {
        const response = await request('/v1/timeline?include=followups&after=' + encodeURIComponent(cursor), session, {signal:ctrl.signal})
        const page = await response.json()
        if (ctrl.signal.aborted) return
        mergePage(page)
        cursor = page.more && page.after ? page.after : null
        if (page.after) { setAfter(page.after); afterRef.current = page.after }
      }
      if (!cursor) setTimelineError('')
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setTimelineError('无法加载最新消息')
    } finally {
      if (!syncController.current?.signal.aborted) syncController.current = null
    }
  }, [session, mergePage, onUnauthorized])

  const refreshLatest = useCallback(async () => {
    try {
      const response = await request('/v1/timeline?include=followups', session)
      const page = await response.json()
      mergePage(page)
      setTimelineError('')
    } catch (e) {
      if (e.status === 401) onUnauthorized()
    }
  }, [session, mergePage, onUnauthorized])

  const loadInitial = useCallback(async () => {
    controller.current?.abort()
    setPendingTurn(null)
    const ctrl = new AbortController()
    controller.current = ctrl
    setPhase('loading')
    setTimelineError('')
    try {
      const response = await request('/v1/timeline?include=followups', session, {signal:ctrl.signal})
      const page = await response.json()
      if (ctrl.signal.aborted) return
      setItems(page.items || [])
      setConvId(page.conversation_id)
      setRevision(page.revision)
      setBefore(page.before || null)
      setHasEarlier(Boolean(page.more && page.before))
      setAfter(page.after || null)
      afterRef.current = page.after || null
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setTimelineError('无法加载对话')
    } finally {
      if (!ctrl.signal.aborted) { setPhase(''); setLoaded(true) }
    }
  }, [session, onUnauthorized])

  useEffect(() => {
    loadInitial()
    refreshList(new AbortController().signal)
    const timer = setInterval(() => { if (!document.hidden) afterRef.current ? syncNewer() : refreshLatest() }, 15000)
    const onVisible = () => { if (!document.hidden) afterRef.current ? syncNewer() : refreshLatest() }
    document.addEventListener('visibilitychange', onVisible)
    window.addEventListener('focus', onVisible)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
      window.removeEventListener('focus', onVisible)
      controller.current?.abort()
      syncController.current?.abort()
      deltaBatcher.current?.cancel()
      deltaBatcher.current = null
    }
  }, [loadInitial, syncNewer, refreshLatest, refreshList, session])

  useLayoutEffect(() => {
    const node = log.current
    if (!node) return
    if (heightBefore.current !== null) {
      node.scrollTop += node.scrollHeight - heightBefore.current
      heightBefore.current = null
    } else if (stick.current) node.scrollTop = node.scrollHeight
  }, [items, pendingTurn, phase])

  useLayoutEffect(() => {
    input.current.style.height = 'auto'
    input.current.style.height = Math.min(input.current.scrollHeight, 160) + 'px'
  }, [draft])

  async function earlier() {
    if (!before || busy || phase === 'loading') return
    const ctrl = new AbortController()
    controller.current = ctrl
    setPhase('loading')
    try {
      const response = await request('/v1/timeline?include=followups&before=' + encodeURIComponent(before), session, {signal:ctrl.signal})
      const page = await response.json()
      if (ctrl.signal.aborted) return
      if (page.items?.length) {
        heightBefore.current = log.current?.scrollHeight ?? null
        setItems(current => mergeItems(current, page.items))
      }
      setBefore(page.before || null)
      setHasEarlier(Boolean(page.more && page.before))
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setError(explain(e))
    } finally { if (!ctrl.signal.aborted) setPhase('') }
  }

  function start(name) {
    controller.current?.abort()
    const ctrl = new AbortController()
    controller.current = ctrl
    setError('')
    setPhase(name)
    return ctrl
  }

  function stop() {
    deltaBatcher.current?.flush()
    deltaBatcher.current?.cancel()
    deltaBatcher.current = null
    controller.current?.abort()
    setPendingTurn(item => item && {...item, pending:false, progress:null, error:'已停止生成'})
    setPhase('')
    syncNewer()
  }

  async function send(message = draft, choice, followup = null, selection = null) {
    const question = (selection ?? message).trim()
    if (!question || busy || tooLong) return
    const ctrl = start('stream')
    stick.current = true
    if (!choice && !followup) setDraft('')
    const shown = selection ?? question
    let turn = {question: shown, answer:'', pending:true, choice, followup,
      progress:{started:performance.now(), current:null, completed:[]}}
    setPendingTurn(turn)
    deltaBatcher.current?.cancel()
    const batcher = createFrameBatcher(next => {
      if (!ctrl.signal.aborted) setPendingTurn(next)
    })
    deltaBatcher.current = batcher
    let firstAnswerPainted = false
    try {
      const response = await request('/v1/chat', session, {
        method:'POST', signal:ctrl.signal,
        headers:{'Content-Type':'application/json', Accept:'text/event-stream'},
        body:JSON.stringify({
          message: question, timeline:true,
          autonomy: session.work_updates || undefined,
          choice, followup: followup ? {id: followup.id, option: followup.option} : undefined,
        }),
      })
      const done = await streamChat(response, ({trace, text, status}) => {
        if (ctrl.signal.aborted) return
        let progress = turn.progress
        let immediate = false
        if (text?.trim()) {
          progress = null
          if (!firstAnswerPainted) {
            firstAnswerPainted = true
            immediate = true
          }
        } else if (status && progress) {
          progress = advanceProgress(progress, status)
          immediate = true
        }
        turn = {...turn, trace:trace || turn.trace, answer:turn.answer + (text || ''), progress}
        batcher.push(turn, immediate)
      }, convId)
      if (ctrl.signal.aborted) return
      batcher.flush()
      batcher.cancel()
      setPendingTurn(null)
      setConvId(done.conversation_id)
      setRevision(done.revision)
      const committed = {
        kind:'turn', target:done.conversation_id, at:Date.now() * 1000,
        turn:{revision:done.revision, question:shown, answer:turn.answer,
          suggestions:done.suggestions, choice:done.choice ?? choice ?? undefined},
        trace:turn.trace,
      }
      setItems(current => {
        const next = mergeItems(current, [committed])
        if (!followup) return next
        return next.map(item => item.kind === 'followup' && item.target === followup.id
          ? {...item, followup:{...item.followup, selected:followup.option}} : item)
      })
      refreshLatest()
      refreshList(new AbortController().signal)
    } catch (e) {
      batcher.cancel()
      if (ctrl.signal.aborted) return
      if (e.status === 401) { setPendingTurn(null); onUnauthorized() }
      else {
        setPendingTurn({...turn, pending:false, progress:null, trace:e.trace || turn.trace, error:explain(e)})
        afterRef.current ? syncNewer() : refreshLatest()
      }
    } finally {
      batcher.cancel()
      if (deltaBatcher.current === batcher) deltaBatcher.current = null
      if (!ctrl.signal.aborted) setPhase('')
    }
  }

  async function dismissFollowup(id) {
    try {
      await request('/v1/followups', session, {
        method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({kind:'dismiss', event:id}),
      })
      setItems(current => current.map(item => item.kind === 'followup' && item.target === id
        ? {...item, followup:{...item.followup, selected:-1}} : item))
    } catch (e) {
      if (e.status === 401) onUnauthorized()
      else refreshLatest()
    }
  }

  async function dismissSuggestions(revision) {
    try {
      await request('/v1/timeline', session, {
        method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({revision}),
      })
      setItems(current => current.map(item => item.kind === 'turn' && item.turn?.revision === revision
        ? {...item, turn:{...item.turn, suggestions_dismissed:true}} : item))
    } catch (e) {
      if (e.status === 401) onUnauthorized()
      else if (e.status === 409) refreshLatest()
    }
  }

  const retryPending = () => pendingTurn && send(pendingTurn.question, pendingTurn.choice,
    pendingTurn.followup ? {id: pendingTurn.followup.id, option: pendingTurn.followup.option} : null, pendingTurn.question)

  const renderItem = (item, index) => {
    const prev = items[index - 1]
    const header = !prev || dayOf(prev.at) !== dayOf(item.at) ?
      <div className="pa-day" key={itemKey(item) + '-day'}>{new Date(item.at / 1000).toLocaleDateString('zh-CN', {year:'numeric', month:'long', day:'numeric'})}</div> : null
    let body
    if (item.turn) {
      const turn = item.turn
      const selected = choices[item.target + '-' + turn.revision] || null
      const activeChoice = !pendingTurn && turn.revision === revision && item.target === convId &&
        !turn.suggestions_dismissed && Boolean(turn.suggestions?.length)
      body = <Turn key={itemKey(item)} item={item}
        operator={session.operator} busy={busy}
        selected={selected}
        choose={activeChoice ? (message, choice) => send(message, choice) : undefined}
        tools={activeChoice ? {
          refresh: () => send('换一批', {revision: turn.revision, refresh: true}),
          dismiss: () => dismissSuggestions(turn.revision),
        } : undefined}/>
    } else if (item.followup) {
      body = <FollowupCard key={itemKey(item)} item={item} update={item.followup} busy={busy}
        choose={(label, id, option) => send(label, null, {id, option}, label)}
        dismiss={dismissFollowup}
        openWorkflow={setWorkflowsOpen} openAction={setReviewing} openTasks={() => setTasksOpen(true)}/>
    } else if (item.kind === 'workflow' || item.kind === 'action') {
      body = <Card key={itemKey(item)} item={item}
        open={() => item.kind === 'workflow' ? setWorkflowsOpen(item.target) : setReviewing(item.target)}/>
    } else {
      return null
    }
    return <React.Fragment key={itemKey(item)}>{header}{body}</React.Fragment>
  }

  return (
    <div className="pa-chat">
      <main>
        <header>
          <a href="/chat" className="pa-logo"><img alt="" width="26" src="/mark.svg" />Personal Agent</a>
          <button className="pa-task-open" aria-haspopup="dialog" onClick={() => setWorkflowsOpen(true)}><FileText size={16}/>工作流</button>
          <button className="pa-task-open" aria-haspopup="dialog" onClick={() => setTasksOpen(true)}><ListChecks size={16}/>任务与授权</button>
          {session.operator && <a className="pa-task-open" href="/trace"><Activity size={16}/>请求链路</a>}
          <button aria-label="退出登录" onClick={onLogout}><LogOut size={17}/></button>
        </header>
        <div className={'pa-workspace' + (empty ? ' pa-empty' : '')}>
          {empty ? <section className="pa-welcome">
            <div className="pa-art" aria-hidden="true"/>
            <h1>今天想聊点什么？</h1>
          </section> :
          <div className="pa-log" ref={log} onScroll={e => {
            const n = e.currentTarget
            stick.current = n.scrollHeight - n.scrollTop - n.clientHeight < 60
            setJump(!stick.current)
          }}>
            <div className="pa-column">
              {hasEarlier && <button className="pa-more" disabled={busy} onClick={earlier}>
                {phase === 'loading' ? '正在读取…' : '加载更早的消息'}</button>}
              {phase === 'loading' && !items.length && <div className="pa-thinking"><LoaderCircle className="pa-spin" size={16}/>正在读取对话</div>}
              {timelineError && <p className="pa-error" role="alert">{timelineError}
                <button onClick={loadInitial}>重试</button></p>}
              {items.map(renderItem)}
              {pendingTurn && <Turn item={{kind:'turn', target:convId, at:Date.now()*1000,
                  turn:{revision:revision+1, question:pendingTurn.question, answer:pendingTurn.answer},
                  progress:pendingTurn.progress,
                  pending:pendingTurn.pending !== false, error:pendingTurn.error, trace:pendingTurn.trace}}
                operator={session.operator} busy={busy}
                retry={pendingTurn.error ? retryPending : undefined}/>}
            </div>
          </div>}
          <div className="pa-column pa-compose">
            {jump && !empty && <button className="pa-jump" aria-label="回到底部" onClick={() => { log.current.scrollTop = log.current.scrollHeight; stick.current = true; setJump(false) }}><ChevronDown size={18}/></button>}
            {error && <div className="pa-error" role="alert">{error}<button aria-label="关闭提示" onClick={() => setError('')}><X size={16}/></button></div>}
            <form onSubmit={e => {e.preventDefault();send()}}>
              <textarea ref={input} aria-label="消息" autoComplete="off" rows={1} value={draft} placeholder="输入消息…" onChange={e => setDraft(e.target.value)}
                onKeyDown={e => {
                  if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && e.keyCode !== 229 && !matchMedia('(pointer: coarse)').matches) {
                    e.preventDefault()
                    if (!tooLong) send()
                  }
                }}/>
              <div>
                {tooLong ? <span className="pa-error">消息超过 8192 字节，请缩短内容。</span> : <span><ShieldCheck size={14}/>对话加密保存</span>}
                {streaming ? <button type="button" className="pa-send" aria-label="停止生成" onClick={stop}><Square fill="currentColor" size={14}/></button> :
                  <button type="submit" className="pa-send" aria-label="发送消息" disabled={busy || !draft.trim() || tooLong}><ArrowUp size={20}/></button>}
              </div>
            </form>
            {empty && <div className="pa-examples">
              {suggestions.map(([Icon,label,example]) => <button key={label} onClick={() => {setDraft(example);input.current.focus()}}><Icon size={15}/>{label}</button>)}
            </div>}
          </div>
        </div>
      </main>
      <ErrorBoundary>
        <Suspense fallback={null}>
          {workflowsOpen && <Workflows initialID={typeof workflowsOpen === 'string' ? workflowsOpen : ''} session={session} onUnauthorized={onUnauthorized} close={() => setWorkflowsOpen(false)}/>}
          {tasksOpen && <Tasks session={session} onUnauthorized={onUnauthorized} close={() => setTasksOpen(false)}
            conversations={conversations} active={convId} revision={!busy && revision || undefined}/>}
          {reviewing && <ActionReview session={session} onUnauthorized={onUnauthorized} id={reviewing}
            close={() => setReviewing('')} onDone={syncNewer}/>}
        </Suspense>
      </ErrorBoundary>
    </div>
  )
}
