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
  ['start','开始'], ['end','结束'], ['mail_action','邮件操作'], ['message_id','邮件'],
]

export default function ActionReview({ session, onUnauthorized, id, close, onDone }) {
  const dialog = useRef(null)
  const controller = useRef(null)
  const [action, setAction] = useState(null)
  const [error, setError] = useState('')
  const [conflicts, setConflicts] = useState(null)
  const [busy, setBusy] = useState(false)

  const load = useCallback(async signal => {
    try {
      const response = await request('/v1/actions/' + id, session, {signal})
      const data = await response.json()
      if (!signal.aborted) { setAction(data); setError('') }
    } catch (e) {
      if (signal.aborted) return
      if (e.status === 401) onUnauthorized()
      else setError(explain(e))
    }
  }, [session, id, onUnauthorized])

  useEffect(() => {
    const node = dialog.current
    node.showModal()
    const ctrl = new AbortController()
    load(ctrl.signal)
    return () => { ctrl.abort(); controller.current?.abort(); node.close() }
  }, [load])

  async function decide(decision, force = false) {
    if (controller.current) return
    const ctrl = new AbortController()
    controller.current = ctrl
    setBusy(true)
    setError('')
    setConflicts(null)
    try {
      const response = await request('/v1/actions/' + id, session, {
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
    {!action && !error && <p role="status">正在读取操作…</p>}
    {error && <p className="pa-error" role="alert">{error}</p>}
    {conflicts?.length > 0 && <ul className="pa-conflicts">
      {conflicts.map((item, i) => <li key={i}>{item}</li>)}
    </ul>}
    {action && <>
      <p className="pa-action-status" data-status={action.status}>{status}</p>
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
          <button className="pa-primary" disabled={busy} onClick={() => decide('approve')}>批准执行</button>
          {conflicts?.length > 0 && <button disabled={busy} onClick={() => decide('approve', true)}>仍然批准</button>}
          <button disabled={busy} onClick={() => decide('cancel')}>取消</button>
        </>}
        {!pending && <button onClick={close}>关闭</button>}
        {pending && !conflicts?.length && <button onClick={close}>稍后处理</button>}
      </div>
    </>}
  </dialog>
}
