import React, { useEffect, useState } from 'react'
import { FlaskConical, ChevronDown } from 'lucide-react'
import { request } from './api'
import { count, elapsed } from './traceUsage'
import './Experiments.css'

const prompts = { default: '默认', concise: '精简', guided: '讲解' }
const models = { auto: '自动路由', primary: '主模型', fast: '快速模型' }
const config = arm => prompts[arm.prompt] + ' · ' + models[arm.model]
const rate = (n, total) => total ? (100 * n / total).toFixed(1) + '%' : '—'
const money = n => Number.isFinite(n) ? '¥' + n.toFixed(6) : '—'
const votes = a => a.helpful + a.unhelpful
const tokens = a => a.input_tokens + a.output_tokens

export function Assignment({ value }) {
  return <div className="ab-assignment">实验 #{value.id} · {value.arm} 组 · {config(value)} <code>{value.version}</code></div>
}

const ratio = (n, total) => total ? n / total : null
const averageCost = a => a.calls && a.priced_calls === a.calls && Number.isFinite(a.cost_cny)
  ? ratio(a.cost_cny, a.requests) : null

function Change({ arms, measure, points }) {
  if (!measure || arms.some(a => !a)) return null
  const [base, next] = arms.map(measure)
  if (![base, next].every(Number.isFinite) || (!points && !base)) return null
  const delta = 100 * (next - base) / (points ? 1 : base)
  const change = Number(delta.toFixed(1))
  return <span className="ab-delta">{change === 0 ? '持平' :
    (change > 0 ? '+' : '') + change.toFixed(1) + (points ? ' 个百分点' : '%')}</span>
}

const metrics = [
  ['请求成功率', a => rate(a.success, a.requests), a => a.success + ' / ' + a.requests + ' 条', a => ratio(a.success, a.requests), true],
  ['好评率', a => rate(a.helpful, votes(a)), a => '有帮助 ' + a.helpful + ' · 没帮助 ' + a.unhelpful, a => ratio(a.helpful, votes(a)), true],
  ['评价覆盖率', a => rate(votes(a), a.success), a => votes(a) + ' / ' + a.success + ' 条', a => ratio(votes(a), a.success), true],
  ['响应 P95', a => a.success ? elapsed(a.p95_us) : '—', a => a.success ? 'P50 ' + elapsed(a.p50_us) : '无成功请求', a => a.success ? a.p95_us : null],
  ['首字 P50', a => a.stream_samples ? elapsed(a.first_token_p50_us) : '—', a => a.stream_samples + ' 条流式回答', a => a.stream_samples ? a.first_token_p50_us : null],
  ['平均 Token / 请求', a => a.requests ? count(Math.round(tokens(a) / a.requests)) : '—',
    a => '输入 ' + count(a.input_tokens) + ' · 输出 ' + count(a.output_tokens), a => ratio(tokens(a), a.requests)],
  ['总费用（已计价）', a => money(a.cost_cny), a => '计价 ' + a.priced_calls + ' / ' + a.calls + ' 次'],
  ['平均费用 / 请求', a => money(averageCost(a)),
    a => a.estimated_calls + ' 次用量估算', averageCost],
  ['模型回退', a => a.fallbacks + ' 次', a => '预算拦截 ' + a.blocked + ' 次'],
]

function Comparison({ rows }) {
  const [id, setID] = useState('')
  const versions = [...new Set(rows.map(r => r.id + '/' + r.version))]
  const selected = versions.includes(id) ? id : versions[0]
  const groups = rows.filter(a => a.id + '/' + a.version === selected)
  const arms = ['A','B'].map(label => groups.find(a => a.arm === label))
  return <>
    <div className="ab-toolbar">
      <select aria-label="选择实验版本" value={selected} onChange={e => setID(e.target.value)}>
        {versions.map(v => <option key={v} value={v}>实验 #{v.replace('/', ' · ')}</option>)}
      </select>
      <span>{groups[0].active ? '当前配置' : '历史配置'} · 近 7 个 UTC 自然日</span>
    </div>
    <table aria-label="A/B 实验指标">
      <thead><tr><th scope="col">指标</th>{arms.map((a, i) =>
        <th scope="col" key={i}>{i === 0 ? 'A 组' : 'B 组'}<small>{a ? config(a) : '暂无样本'}</small></th>)}</tr></thead>
      <tbody>{metrics.map(([label, value, hint, measure, points]) =>
        <tr key={label}><th scope="row">{label}</th>{arms.map((a, i) =>
          <td key={i}>{a ? <>{value(a)}{i === 1 && <Change arms={arms} measure={measure} points={points}/>}<small>{hint(a)}</small></> : '—'}</td>)}</tr>)}</tbody>
    </table>
    <p>变化值以 A 组为基准，按请求统计，不受链路列表筛选影响。好评率只计算主动评价，耗时只计算成功请求。回退用量归入原组，计价不全时不显示平均费用。</p>
    <p>同一用户可能多次提问。样本少或评价覆盖率低时，结果仅供参考。</p>
  </>
}

export default function Experiments({ session, reload, onUnauthorized }) {
  const [open, setOpen] = useState(false)
  const [rows, setRows] = useState(null)
  const [error, setError] = useState(false)
  useEffect(() => {
    if (!open) return
    const ctrl = new AbortController()
    setError(false)
    setRows(null)
    async function load() {
      try {
        const res = await request('/v1/experiments', session, { signal: ctrl.signal })
        const data = await res.json()
        if (!Array.isArray(data)) throw new Error()
        if (!ctrl.signal.aborted) setRows(data)
      } catch (err) {
        if (ctrl.signal.aborted) return
        if (err.status === 401) onUnauthorized()
        else setError(true)
      }
    }
    load()
    return () => ctrl.abort()
  }, [open, reload, session, onUnauthorized])
  return <section className="ab-view">
    <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
      <FlaskConical size={17}/>A/B 实验对比<ChevronDown size={16}/>
    </button>
    {open && (rows?.length ? <Comparison rows={rows}/> : <p role="status">{error ?
      '无法读取实验数据，请刷新重试。' : rows ? '暂无实验配置或近期记录。' : '正在汇总实验数据…'}</p>)}
  </section>
}
