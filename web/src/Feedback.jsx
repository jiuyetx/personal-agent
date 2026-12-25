import React, { useEffect, useState } from 'react'
import { ThumbsDown, ThumbsUp } from 'lucide-react'
import { request } from './api'

export default function Feedback({ session, conversation, item, onUnauthorized }) {
  const [rating, setRating] = useState(item.feedback.rating)
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  useEffect(() => { setRating(item.feedback.rating) }, [item.feedback.rating])

  async function choose(value) {
    const next = value === rating ? 0 : value
    setBusy(true)
    setNotice('')
    try {
      await request('/v1/feedback', session, {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ conversation_id: conversation, revision: item.revision, rating: next }),
      })
      setRating(next)
      setNotice(next ? '谢谢反馈' : '已撤销')
    } catch (e) {
      if (e.status === 401) onUnauthorized()
      else setNotice(e.status === 404 ? '回答已删除或评价已过期' : '提交失败，请重试')
    } finally { setBusy(false) }
  }
  return <span className="pa-feedback" role="group" aria-label="评价这条回答">
    {[[1, '有帮助', ThumbsUp], [-1, '没帮助', ThumbsDown]].map(([value, label, Icon]) =>
      <button key={value} disabled={busy} aria-label={label} aria-pressed={rating === value}
        title={rating === value ? '撤销评价' : label} onClick={() => choose(value)}><Icon size={15}/></button>)}
    <span role="status">{notice}</span>
  </span>
}
