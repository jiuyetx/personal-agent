import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Check, X } from 'lucide-react'
import { request, explain } from './api'
import Message from './Message'

const statuses = {
  pending:'待确认', executing:'执行中', executed:'已执行', completed:'已完成',
  uncertain:'结果待核对', failed:'执行失败', cancelled:'已取消', expired:'已过期',
}
const fields = [
  ['account','账号'], ['to','收件人'], ['subject','主题'], ['title','标题'],
  ['event_id','日程编号'], ['start','开始'], ['end','结束'],
  ['reminder_list','提醒列表'], ['due_at','截止时间'], ['notes','备注'],
  ['mail_action','邮件操作'], ['message_id','邮件'],
]

function approveLabel(kind) {
  switch (kind) {
    case 'calendar_update': return '批准改期'
    case 'calendar_cancel': return '批准取消日程'
    default: return '批准执行'
  }
}

export default function ActionReview({ session, onUnauthorized, id, close, onDone }) {
  const dialog = useRef(null)
  const controller = useRef(null)
  const [selected, setSelected] = useState(null)
  const [loaded, setAction] = useState(null)
  const [related, setRelated] = useState([])
  const [error, setError] = useState('')
  const [conflicts, setConflicts] = useState(null)
  const [busy, setBusy] = useState(false)
  const actionId = selected?.root === id ? selected.actionId : id
  const action = loaded?.id === actionId ? loaded : null
  const groupSource = /^proactive:[0-9a-f]{32}$/.test(action?.source || '') ? action.source : ''

  const load = useCallback(async signal => {
    try {
      const response = await request('/v1/actions/' + actionId, session, {signal})
      const data = await response.json()
      if (!signal.aborted) { setAction(data); setError('') }
    } catch (e) {
      if (signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setError(explain(e))
    }
  }, [session, actionId, onUnauthorized])

  useEffect(() => {
    const node = dialog.current
    node.showModal()
    return () => { controller.current?.abort(); node.close() }
  }, [])

  useEffect(() => {
    const ctrl = new AbortController()
    setAction(null)
    setError('')
    setConflicts(null)
    load(ctrl.signal)
    return () => ctrl.abort()
  }, [load])

  useEffect(() => {
    setRelated([])
    if (!groupSource) return
    const ctrl = new AbortController()
    request('/v1/actions', session, {signal:ctrl.signal})
      .then(response => response.json())
      .then(items => {
        if (!ctrl.signal.aborted) setRelated(items.filter(item => item.source === groupSource))
      })
      .catch(e => { if (!ctrl.signal.aborted && e.status === 401) onUnauthorized() })
    return () => ctrl.abort()
  }, [session, groupSource, onUnauthorized])

  async function decide(decision, force = false) {
    if (!action || controller.current) return
    const ctrl = new AbortController()
    controller.current = ctrl
    setBusy(true)
    setError('')
    setConflicts(null)
    try {
      const response = await request('/v1/actions/' + actionId, session, {
        method:'POST', signal:ctrl.signal,
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({action:decision, force}),
      })
      const data = await response.json()
      if (!ctrl.signal.aborted) {
        setAction(data)
        onDone?.()
      }
    } catch (e) {
      if (ctrl.signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else if (e.status === 409 && e.data?.conflicts) {
        setConflicts(e.data.conflicts)
        setError('日程与已有安排冲突')
      } else setError(explain(e))
    } finally {
      if (!ctrl.signal.aborted) { controller.current = null; setBusy(false) }
    }
  }

  const pending = action?.status === 'pending'
  const status = action ? (statuses[action.status] || action.status) : ''
  const receipt = action?.receipt

  return <dialog ref={dialog} className="pa-dialog pa-action" onCancel={close} aria-labelledby="pa-action-title">
    <div className="pa-action-head">
      <h2 id="pa-action-title">{action?.summary || '操作详情'}</h2>
      <button aria-label="关闭操作详情" onClick={close} autoFocus><X size={18}/></button>
    </div>
    {related.length > 1 && <nav aria-label="同一事件的草案" className="pa-action-buttons">
      {related.map(item => <button key={item.id} type="button" disabled={busy}
        aria-pressed={item.id === actionId}
        onClick={() => {
          if (item.id !== actionId) {
            setAction(null)
            setSelected({root:id, actionId:item.id})
          }
        }}>{item.summary}</button>)}
    </nav>}
    {!action && !error && <p role="status">正在读取操作…</p>}
    {error && <p className="pa-error" role="alert">{error}</p>}
    {conflicts?.length > 0 && <ul className="pa-conflicts">
      {conflicts.map((item, i) => <li key={i}>{item}</li>)}
    </ul>}
    {action && <>
      <p className="pa-action-status" data-status={action.status}>{status}</p>
      {action.tainted && <p className="pa-error" role="alert">风险提示：此操作提案来自包含外部网页或邮件的上下文，请仔细核对收件人、时间与内容后再批准。</p>}
      {action.preview && <dl className="pa-action-fields">
        {fields.map(([key,label]) => action.preview[key] ?
          <div key={key}><dt>{label}</dt><dd><Message text={String(action.preview[key])}/></dd></div> : null)}
        {action.preview.body && <div><dt>内容</dt><dd><Message text={action.preview.body}/></dd></div>}
      </dl>}
      {receipt && (receipt.ok || receipt.detail || receipt.error) && <div className="pa-action-receipt">
        {receipt.ok && <p><Check size={14}/>已完成{receipt.detail ? '：' + receipt.detail : ''}</p>}
        {receipt.error && <p className="pa-error">{receipt.error}</p>}
        {receipt.detail && !receipt.ok && <p>{receipt.detail}</p>}
      </div>}
      <div className="pa-action-buttons">
        {pending && <>
          {action.kind === 'ios_reminder_create'
            ? <span className="pa-note">请在 iPhone 客户端确认写入系统提醒</span>
            : <button className="pa-primary" disabled={busy} onClick={() => decide('approve')}>{approveLabel(action.kind)}</button>}
          {conflicts?.length > 0 && <button disabled={busy} onClick={() => decide('approve', true)}>仍然批准</button>}
          <button disabled={busy} onClick={() => decide('cancel')}>取消</button>
        </>}
        {!pending && <button onClick={close}>关闭</button>}
        {pending && !conflicts?.length && <button onClick={close}>稍后处理</button>}
      </div>
    </>}
  </dialog>
}
