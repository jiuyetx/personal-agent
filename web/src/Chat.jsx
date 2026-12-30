import React, { useState, useEffect, useRef, useCallback, useLayoutEffect } from 'react'
import {
  Activity, ArrowUp, Check, ChevronDown, Clipboard, FilePenLine, Lightbulb,
  ListChecks, LoaderCircle, LogOut, Menu, MessageCircle, PanelLeft,
  RotateCcw, ShieldCheck, Square, SquarePen, Trash2, X,
} from 'lucide-react'
import { request, streamChat, explain } from './api'
import Message from './Message'
import Tasks from './Tasks'
import Workflows from './Workflows'

const suggestions = [
  [Lightbulb, '探索新知识', '用生活中的例子，帮我理解'],
  [FilePenLine, '润色文字', '请帮我润色下面这段话，让它更清晰自然。\n'],
  [ListChecks, '制定计划', '请帮我把下面的目标拆解成一周内可执行的计划。\n'],
]

function conversationTime(item) {
  return new Date(item.updated_at).toLocaleString('zh-CN', {
    month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false,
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

function Replies({ item, selected, choose, disabled }) {
  if (!item.suggestions?.length) return null
  return <div className="pa-replies" role="group" aria-label="建议回复">
    {item.suggestions.map(({title, reason}, i) => {
      const picked = selected?.includes(i + 1) ?? false
      return <button key={title} disabled={disabled || !choose} aria-pressed={picked}
        onClick={() => choose(title, {revision: item.revision, options: [i + 1]})}>
        <span>{title}{choose && i === 0 && reason && <small>{reason}</small>}</span>
        {picked && <Check size={20} aria-hidden="true"/>}
      </button>
    })}
  </div>
}

function Turn({ item, operator, retry, selected, choose, busy }) {
  return (
    <article className="pa-turn">
      <div className="pa-question"><Message text={item.question}/></div>
      <section className="pa-answer">
        <img src="/mark.svg" width="28" height="28" alt="Personal Agent" />
        <div>
          <div className="pa-answer-text">
            {item.answer && <Message text={item.answer}/>}
            {item.pending && (item.answer ? <span className="pa-cursor"/> : <span className="pa-thinking"><LoaderCircle className="pa-spin" size={15}/>正在思考</span>)}
          </div>
          <Replies item={item} selected={selected} choose={choose} disabled={busy}/>
          {item.error && <p className="pa-error" role="alert">{item.error}</p>}
          {!item.pending && <div className="pa-actions">
            {item.answer && <Copy text={item.answer}>复制</Copy>}
            {item.trace && <Copy text={item.trace}>Trace ID · {item.trace.slice(0,8)}</Copy>}
            {operator && item.trace && <a href={'/trace?id=' + encodeURIComponent(item.trace)}><Activity size={14}/>查看链路</a>}
            {item.error && <button onClick={retry}><RotateCcw size={14}/>重新发送</button>}
          </div>}
        </div>
      </section>
    </article>
  )
}

function ConfirmDelete({ remove, close }) {
  const dialog = useRef(null)
  useEffect(() => { dialog.current.showModal() }, [])
  return <dialog className="pa-dialog" ref={dialog} onCancel={close} aria-labelledby="pa-confirm">
    <h2 id="pa-confirm">删除这段对话？</h2>
    <p>全部消息、相关任务和结果将被删除，无法撤销。</p>
    <div>
      <button onClick={close} autoFocus>取消</button>
      <button className="pa-danger" onClick={remove}>确认删除</button>
    </div>
  </dialog>
}

function WorkUpdates({ session, onUnauthorized, openWorkflow, empty }) {
  const [items, setItems] = useState([])
  useEffect(() => {
    const ctrl = new AbortController()
    let loading = false
    async function refresh() {
      if (document.hidden || loading) return
      loading = true
      try {
        const response = await request('/v1/timeline?include=work', session, {signal: ctrl.signal})
        const results = await response.json()
        if (!ctrl.signal.aborted && Array.isArray(results)) setItems(results)
      } catch (e) {
        if (e.status === 401 && !ctrl.signal.aborted) onUnauthorized()
      } finally { loading = false }
    }
    refresh()
    const timer = setInterval(refresh, 15000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      ctrl.abort()
      clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [session, onUnauthorized])

  if (!items.length) return null
  return <section className="pa-deliveries" aria-label="最近的工作结果" aria-live="polite">
    {items.map(({target, at, followup: work}, index) =>
      <details key={target} open={empty && index === 0}>
        <summary><time>{conversationTime({updated_at: at / 1000})}</time>{work.title || '工作已完成'}</summary>
        <p>{work.detail}</p>
        {work.target_kind === 'workflow' && <button onClick={() => openWorkflow(work.target)}>查看任务详情</button>}
      </details>)}
  </section>
}

export default function Chat({ session, onLogout, onUnauthorized }) {
  const [list, setList] = useState([])
  const [listError, setListError] = useState('')
  const [active, setActive] = useState('')
  const [turns, setTurns] = useState([])
  const [draft, setDraft] = useState('')
  const [phase, setPhase] = useState('')
  const [error, setError] = useState('')
  const [tasksOpen, setTasksOpen] = useState(false)
  const [workflowsOpen, setWorkflowsOpen] = useState(false)
  const [deleting, setDeleting] = useState('')
  const [pendingTurn, setPendingTurn] = useState(null)
  const [sidebar, setSidebar] = useState(() => matchMedia('(min-width: 761px)').matches)
  const [jump, setJump] = useState(false)
  const listController = useRef(null)
  const controller = useRef(null)
  const input = useRef(null)
  const log = useRef(null)
  const stick = useRef(true)
  const heightBefore = useRef(null)
  const busy = Boolean(phase)
  const streaming = phase === 'stream'
  const empty = !turns.length && !pendingTurn && !busy && !active
  const tooLong = new TextEncoder().encode(draft).length > 8192

  const refresh = useCallback(async () => {
    listController.current?.abort()
    const ctrl = new AbortController()
    listController.current = ctrl
    try {
      const response = await request('/v1/conversations', session, {signal: ctrl.signal})
      const items = await response.json()
      if (!ctrl.signal.aborted) { setList(items); setListError('') }
    } catch (e) {
      if (!ctrl.signal.aborted) {
        if (e.status === 401) onUnauthorized()
        else setListError('无法加载对话')
      }
    }
  }, [session, onUnauthorized])

  useEffect(() => {
    refresh()
    const desktop = matchMedia('(min-width: 761px)')
    const onBreakpoint = () => setSidebar(desktop.matches)
    desktop.addEventListener('change', onBreakpoint)
    function closeSidebar(e) { if (e.key === 'Escape' && !e.target.closest('dialog')) setSidebar(false) }
    document.addEventListener('keydown', closeSidebar)
    return () => {
      desktop.removeEventListener('change', onBreakpoint)
      document.removeEventListener('keydown', closeSidebar)
      listController.current?.abort()
      controller.current?.abort()
    }
  }, [refresh])

  useLayoutEffect(() => {
    const node = log.current
    if (!node) return
    if (heightBefore.current !== null) {
      node.scrollTop += node.scrollHeight - heightBefore.current
      heightBefore.current = null
    } else if (stick.current) node.scrollTop = node.scrollHeight
  }, [turns, pendingTurn, phase])

  useLayoutEffect(() => {
    input.current.style.height = 'auto'
    input.current.style.height = Math.min(input.current.scrollHeight, 160) + 'px'
  }, [draft])

  function start(name) {
    controller.current?.abort()
    const ctrl = new AbortController()
    controller.current = ctrl
    setError('')
    setPhase(name)
    return ctrl
  }

  function select(id) {
    if (matchMedia('(max-width: 760px)').matches) setSidebar(false)
    if (id && id === active && streaming) return
    controller.current?.abort()
    stick.current = true
    setActive(id)
    setDraft('')
    setPendingTurn(null)
    setError('')
    setTurns([])
    setPhase('')
    setJump(false)
    if (id) load(id)
    else input.current.focus()
  }

  async function load(id, before) {
    const ctrl = start('loading')
    try {
      const path = '/v1/conversations/' + id + (before ? '?before=' + before : '')
      const response = await request(path, session, {signal:ctrl.signal})
      const history = await response.json()
      if (ctrl.signal.aborted) return
      if (before) heightBefore.current = log.current.scrollHeight
      setTurns(prev => [...history, ...prev])
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setError(explain(e))
    } finally { if (!ctrl.signal.aborted) setPhase('') }
  }

  async function remove() {
    const id = deleting
    setDeleting('')
    const ctrl = start('deleting')
    try {
      await request('/v1/conversations/' + id, session, {method:'DELETE', signal:ctrl.signal})
      if (ctrl.signal.aborted) return
      setList(items => items.filter(item => item.conversation_id !== id))
      if (active === id) select('')
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else { setError(explain(e)); refresh() }
    } finally { if (!ctrl.signal.aborted) setPhase('') }
  }

  function stop() {
    controller.current?.abort()
    setPendingTurn(item => item && { ...item, pending:false, error:'已停止生成' })
    setPhase('')
    refresh()
  }

  async function send(message = draft, choice) {
    const question = message.trim()
    if (!question || busy || (active && !turns.length) || new TextEncoder().encode(question).length > 8192) return
    const ctrl = start('stream')
    stick.current = true
    if (!choice) setDraft('')
    let turn = {question, answer:'', pending:true, choice}
    setPendingTurn(turn)
    try {
      const response = await request('/v1/chat', session, {
        method:'POST', signal:ctrl.signal,
        headers:{'Content-Type':'application/json', Accept:'text/event-stream'},
        body:JSON.stringify({ message:question, conversation_id:active || undefined, autonomy:session.work_updates || undefined, choice }),
      })
      const done = await streamChat(response, ({trace, text}) => {
        if (ctrl.signal.aborted) return
        turn = {...turn, trace:trace || turn.trace, answer:turn.answer + (text || '')}
        setPendingTurn(turn)
      })
      if (ctrl.signal.aborted) return
      setTurns(prev => [...prev, {...turn, revision:done.revision, suggestions:done.suggestions, choice:done.choice ?? choice, pending:false}])
      setPendingTurn(null)
      setActive(done.conversation_id)
      refresh()
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else {
        setPendingTurn({...turn, pending:false, trace:e.trace || turn.trace, error:explain(e)})
        refresh()
      }
    } finally { if (!ctrl.signal.aborted) setPhase('') }
  }

  const current = list.find(item => item.conversation_id === active)

  return (
    <div className={'pa-chat' + (sidebar ? ' pa-sidebar-open' : '')}>
      {sidebar && <button className="pa-overlay" aria-label="关闭导航" onClick={() => setSidebar(false)}/>}
      {sidebar && <aside>
        <div className="pa-side-heading">
          <a href="/chat" className="pa-logo"><img alt="" width="29" src="/mark.svg" /> Personal Agent</a>
          <button onClick={() => setSidebar(false)} aria-label="收起导航"><PanelLeft size={18}/></button>
        </div>
        <button className="pa-new" onClick={() => select('')}><SquarePen size={17}/>新对话</button>
        <div className="pa-recent">最近对话<button aria-label="刷新对话列表" onClick={refresh}><RotateCcw size={14}/></button></div>
        <nav>
          {listError ? <button onClick={refresh}>{listError}，重试</button> : !list.length && <p>暂无对话记录</p>}
          {list.map(item => <div className={active === item.conversation_id ? 'pa-selected' : ''} key={item.conversation_id}>
            <button onClick={() => select(item.conversation_id)} title={item.title} aria-current={active === item.conversation_id ? 'true' : undefined}>
              <MessageCircle size={15} aria-hidden/>
              <span className="pa-thread">
                <span className="pa-thread-title" dir="auto">{item.title || '未命名对话'}</span>
                <small><time dateTime={item.updated_at}>{conversationTime(item)}</time><span>{item.revision} 轮</span></small>
              </span>
            </button>
            <button className="pa-trash" disabled={busy} aria-label={'删除 ' + (item.title || conversationTime(item))} onClick={() => setDeleting(item.conversation_id)}><Trash2 size={15}/></button>
          </div>)}
        </nav>
        <footer>
          {session.operator && <a href="/trace"><Activity size={17}/>请求链路</a>}
          <button onClick={onLogout}><LogOut size={17}/>退出登录</button>
        </footer>
      </aside>}
      <main>
        <header>
          {!sidebar && <button aria-label="打开导航" onClick={() => setSidebar(true)}><Menu size={20}/></button>}
          <span>{current?.title || (active ? '历史对话' : '新对话')}</span>
          <button className="pa-task-open" aria-haspopup="dialog" onClick={() => setWorkflowsOpen(true)}>工作流</button>
          <button className="pa-task-open" aria-haspopup="dialog" onClick={() => setTasksOpen(true)}><ListChecks size={17}/>任务与授权</button>
          <button aria-label="新建对话" onClick={() => select('')}><SquarePen size={18}/></button>
        </header>
        {session.work_updates && <WorkUpdates session={session} onUnauthorized={onUnauthorized}
          empty={empty} openWorkflow={setWorkflowsOpen}/>}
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
              {turns[0]?.revision > 1 && <button className="pa-more" disabled={busy} onClick={() => load(active, turns[0].revision)}>加载更早的消息</button>}
              {phase === 'loading' && <div className="pa-thinking"><LoaderCircle className="pa-spin" size={16}/>正在读取对话</div>}
              {turns.map((item, index) => {
                const next = turns[index + 1] ?? (pendingTurn?.pending ? pendingTurn : null)
                const selected = next?.choice?.revision === item.revision ? next.choice.options : null
                const activeChoice = !next && !item.suggestions_dismissed && session.work_updates
                return <Turn key={item.revision} item={item} operator={session.operator} busy={busy}
                  selected={selected} choose={activeChoice ? send : undefined}/>
              })}
              {pendingTurn && <Turn item={pendingTurn} operator={session.operator}
                retry={() => send(pendingTurn.question, pendingTurn.choice)}/>}
            </div>
          </div>}
          <div className="pa-column pa-compose">
            {jump && !empty && <button className="pa-jump" aria-label="回到底部" onClick={() => { log.current.scrollTop = log.current.scrollHeight }}><ChevronDown size={18}/></button>}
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
                  <button type="submit" className="pa-send" aria-label="发送消息" disabled={busy || !draft.trim() || tooLong || (active && !turns.length)}><ArrowUp size={20}/></button>}
              </div>
            </form>
            {empty && <div className="pa-examples">
              {suggestions.map(([Icon,label,example]) => <button key={label} onClick={() => {setDraft(example);input.current.focus()}}><Icon size={15}/>{label}</button>)}
            </div>}
          </div>
        </div>
      </main>
      {workflowsOpen && <Workflows initialID={typeof workflowsOpen === 'string' ? workflowsOpen : ''} session={session} onUnauthorized={onUnauthorized} close={() => setWorkflowsOpen(false)}/>}
      {tasksOpen && <Tasks session={session} onUnauthorized={onUnauthorized} close={() => setTasksOpen(false)}
        conversations={list} active={active} revision={!busy && turns.at(-1)?.revision}/>}
      {deleting && <ConfirmDelete close={() => setDeleting('')} remove={remove}/>}
    </div>
  )
}
