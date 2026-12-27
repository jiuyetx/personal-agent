import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Activity, ClipboardCheck, Download, FileText, RefreshCw, ShieldCheck, Trash2, X } from 'lucide-react'
import { request } from './api'
import './Tasks.css'

const tools = {
  'conversation.export': { name:'导出对话', icon:FileText, file:'conversation.md' },
  'conversation.checklist': { name:'提取待办', icon:ClipboardCheck, file:'checklist.md' },
}
const statuses = {
  pending:'待审批', rejected:'已拒绝', cancelled:'已取消', completed:'已完成',
  failed:'执行失败', expired:'已过期', stale:'对话已更新',
}
const time = value => new Date(value).toLocaleString('zh-CN', {
  month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit', hour12:false,
})
const taskPath = task => '/v1/tasks/' + encodeURIComponent(task.id)

function download(task) {
  const url = URL.createObjectURL(new Blob([task.result], { type:'text/markdown;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = tools[task.tool].file
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function TaskItem({ task, title, enabled, busy, operator, change, detail, view, now }) {
  const [deleting, setDeleting] = useState(false)
  const live = task.status === 'pending' || task.status === 'failed'
  const status = live && now >= Date.parse(task.expires_at) ? 'expired' : task.status
  const label = tools[task.tool].name
  const act = action => change(taskPath(task), {action, attempts:task.attempts})
  return <article className="pt-item" aria-label={label + ' · ' + statuses[status]}>
    <div className="pt-line">
      <strong>{label}</strong>
      <b data-status={status}>{statuses[status]}</b>
      <time dateTime={task.created_at}>{time(task.created_at)}</time>
    </div>
    <p className="pt-title" dir="auto">{title} · 第 {task.revision === 1 ? 1 : Math.max(1, task.revision - 19) + '–' + task.revision} 轮</p>
    {(status === 'pending' || status === 'failed') &&
      <small>有效至 {time(task.expires_at)}{task.attempts > 0 && ' · 已尝试 ' + task.attempts + ' / 3 次'}</small>}
    {status === 'failed' && <p>{task.tool === 'conversation.checklist'
      ? '请检查回答里是否有编号或项目符号列表，提取结果不能超过 256 KiB。'
      : '请检查导出的 Markdown 是否超过 256 KiB。'}</p>}
    {status === 'stale' && <small>请重新打开对话，按最新内容创建任务。</small>}
    {deleting ? <div className="pt-actions">
      <span>永久删除任务和结果？</span>
      <button disabled={busy} onClick={() => setDeleting(false)}>返回</button>
      <button className="pt-danger" disabled={busy} onClick={() => change(taskPath(task), null, 'DELETE')}>确认删除</button>
    </div> : <div className="pt-actions">
      {status === 'pending' && <>
        <button className="pt-primary" disabled={busy || !enabled} onClick={() => act('approve')}>批准并执行</button>
        <button disabled={busy} onClick={() => act('reject')}>拒绝</button>
      </>}
      {status === 'failed' && task.attempts < 3 &&
        <button className="pt-primary" disabled={busy || !enabled} onClick={() => act('retry')}>批准重试</button>}
      {(status === 'pending' || status === 'failed') &&
        <button disabled={busy} onClick={() => act('cancel')}>取消任务</button>}
      {status === 'completed' && <button className="pt-secondary" disabled={busy} onClick={() => view(detail ? null : task)}>
        {detail ? '收起结果' : '查看结果'}
      </button>}
      {detail && <button disabled={busy} onClick={() => download(detail)}><Download size={14}/>下载 Markdown</button>}
      {operator && task.trace_id && <a href={'/trace?id=' + encodeURIComponent(task.trace_id)}><Activity size={14}/>查看链路</a>}
      <button className="pt-remove" disabled={busy} aria-label={'删除任务 ' + label} onClick={() => setDeleting(true)}><Trash2 size={15}/></button>
    </div>}
    {detail && <pre tabIndex={0}>{detail.result || '没有可显示的内容'}</pre>}
  </article>
}

export default function Tasks({ session, onUnauthorized, close, conversations, active, revision }) {
  const dialog = useRef(null)
  const controller = useRef(null)
  const [data, setData] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [detail, setDetail] = useState(null)
  const [revoking, setRevoking] = useState('')
  const [now, setNow] = useState(Date.now)
  const title = id => conversations.find(c => c.conversation_id === id)?.title || '对话 ' + id.slice(0,8)

  // Never replay an ambiguous write. Reload the user's authoritative list first.
  const run = useCallback(async (job) => {
    if (controller.current) return
    const ctrl = new AbortController()
    controller.current = ctrl
    setBusy(true)
    setError('')
    setDetail(null)
    setRevoking('')
    try {
      const api = (path, options) => request(path, session, {...options, signal:ctrl.signal})
      if (job?.read) {
        const result = await (await api(taskPath(job.read))).json()
        if (!ctrl.signal.aborted && result.id === job.read.id && result.status === 'completed') setDetail(result)
        return
      }
      if (job) await api(job.path, {method:job.method, headers:{'Content-Type':'application/json'},
        body:job.body ? JSON.stringify(job.body) : undefined})
      const list = await (await api('/v1/tasks')).json()
      if (!ctrl.signal.aborted) {
        setData(list)
        setNow(Date.now())
      }
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) return onUnauthorized()
      setData(null)
      setError(({
        403:'授权已失效，请刷新后检查工具权限。',
        404:'任务或对话不存在，请刷新列表。',
        409:'任务或对话已有变化，请刷新列表。创建任务前请重新打开最新对话。',
      })[e.status] || '无法确认当前状态，请刷新任务列表后再操作。')
    } finally {
      if (!ctrl.signal.aborted) { controller.current = null; setBusy(false) }
    }
  }, [session, onUnauthorized])

  useEffect(() => {
    const node = dialog.current
    node.showModal()
    run()
    const timer = setInterval(() => setNow(Date.now()), 10000)
    return () => {
      clearInterval(timer)
      controller.current?.abort()
      controller.current = null
      node.close()
    }
  }, [run])

  const change = (path, body, method='POST') => run({path, method, body})
  const grant = (tool, enabled) => change('/v1/grants', {tool, enabled})
  const create = tool => change('/v1/tasks', {tool, conversation_id:active, revision})
  const canCreate = Boolean(active && revision)
  return <dialog ref={dialog} className="pt-dialog" onCancel={close} aria-labelledby="pt-heading">
    <div className="pt-head">
      <h2 id="pt-heading">任务与授权</h2>
      <button aria-label="刷新任务列表" disabled={busy} onClick={() => run()}><RefreshCw size={16} className={busy ? 'pa-spin' : ''}/></button>
      <button aria-label="关闭任务与授权" onClick={close} autoFocus><X size={20}/></button>
    </div>
    <div className="pt-body" aria-busy={busy}>
      {error && <p className="pa-error" role="alert">{error}</p>}
      {!data && busy && <p role="status">正在读取任务…</p>}
      {data && <>
        <section aria-label="工具授权">
          <div className="pt-note"><ShieldCheck size={17}/>授权仅对当前账号有效，每次执行都需审批。任务只读取所选对话最近 20 轮。</div>
          <p className="pt-source">{canCreate ? <>当前对话 · <strong dir="auto">{title(active)}</strong> · 共 {revision} 轮</> : '打开已有对话或完成一轮聊天后即可创建任务。'}</p>
          {Object.entries(tools).map(([tool, {name, icon:Icon}]) => {
            const enabled = data.grants[tool] === true
            return <div key={tool} className="pt-tool">
              <div className="pt-line">
                <Icon size={17}/><strong>{name}</strong>
                <button className="pt-switch" role="switch" aria-label={name + '授权'} aria-checked={enabled} disabled={busy}
                  onClick={() => enabled ? setRevoking(revoking === tool ? '' : tool) : grant(tool,true)}>
                  <i aria-hidden="true"/>{enabled ? '已授权' : '未授权'}
                </button>
                <button className="pt-secondary" aria-label={'创建任务 ' + name} disabled={busy || !enabled || !canCreate}
                  onClick={() => create(tool)}>创建任务</button>
              </div>
              {revoking === tool && <div className="pt-actions">
                <span>撤销将取消此工具待审批和待重试的任务。</span>
                <button onClick={() => setRevoking('')}>保留</button>
                <button className="pt-danger" onClick={() => grant(tool,false)}>确认撤销</button>
              </div>}
            </div>
          })}
        </section>
        <section aria-label="我的任务">
          <h3>我的任务 <small>{data.tasks.length}</small></h3>
          <p>审批有效期 15 分钟。每种工具保留最近 50 条，删除原对话也会清除关联任务和结果。</p>
          {!data.tasks.length && <div className="pt-empty">暂无任务</div>}
          {data.tasks.map(task => Object.hasOwn(tools, task.tool) && <TaskItem key={task.id}
            task={task} title={title(task.conversation_id)} enabled={data.grants[task.tool] === true} busy={busy}
            operator={session.operator} change={change} now={now} detail={detail?.id === task.id ? detail : null}
            view={item => item ? run({read:item}) : setDetail(null)}/>)}
        </section>
      </>}
    </div>
  </dialog>
}
