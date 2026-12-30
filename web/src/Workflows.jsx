import React, {useCallback, useEffect, useRef, useState} from 'react'
import {X} from 'lucide-react'
import {request} from './api'
import './Workflows.css'

const kinds = {web_brief: '网页与资料简报', inbox_agenda: '邮件与日历简报', goal_review: '目标与资料复盘'}
const labels = {...kinds, personal_task: '个人任务'}
const statuses = {active: '进行中', paused: '已暂停', failed: '失败', completed: '已完成', cancelled: '已取消', expired: '已过期'}
const steps = {plan: '拆解任务', previous: '读取上次成果', deliver: '准备交付', web: '读取公开网页', knowledge: '查找知识库', gmail: '读取未读邮件', calendar: '读取未来日程', goal: '读取目标进度', report: '整理来源', summary: '生成模型摘要'}
const problems = {timeout: '执行超时', unavailable: '服务暂不可用', invalid: '输入或授权失效', no_data: '来源已不存在'}
const actions = {active: ['pause', 'cancel'], paused: ['resume', 'cancel'], failed: ['retry', 'cancel']}
const actionLabels = {pause: '暂停', cancel: '取消执行', resume: '恢复', retry: '重试失败步骤'}
const encoder = new TextEncoder()

function newID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('')
}

const messages = {
  400: '请检查输入和连接器选择。',
  403: '当前账号缺少所需权限。',
  404: '这条记录已不存在。',
  409: '状态已变化或达到存储上限，请刷新后重试。',
  429: '已达到任务用量上限，请稍后重试。',
  501: '此服务未配置 Google 连接器。',
}

export default function Workflows({session, close, onUnauthorized, initialID = ''}) {
  const dialog = useRef(null)
  const submission = useRef(null)
  const [tab, setTab] = useState('runs')
  const [runs, setRuns] = useState([])
  const [selected, setSelected] = useState(initialID)
  const [detail, setDetail] = useState(null)
  const [kind, setKind] = useState('web_brief')
  const [goals, setGoals] = useState([])
  const [accounts, setAccounts] = useState([])
  const [files, setFiles] = useState([])
  const [file, setFile] = useState(null)
  const [metrics, setMetrics] = useState([])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const api = useCallback(async (path, {method = 'GET', body, signal} = {}) => {
    const response = await request('/v1/' + path, session, {
      method, signal, ...body && {headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)},
    })
    return response.json()
  }, [session])

  const report = useCallback(e => {
    if (e.name === 'AbortError') return
    if (e.status === 401) onUnauthorized()
    else setError(messages[e.status] || '暂时无法完成操作，请稍后重试。')
  }, [onUnauthorized])

  useEffect(() => { dialog.current.showModal() }, [])
  useEffect(() => {
    const ctrl = new AbortController()
    const options = {signal: ctrl.signal}
    const refresh = () => {
      if (document.hidden) return
      const result = tab === 'runs' ? api('workflows', options).then(setRuns)
        : tab === 'knowledge' ? api('knowledge', options).then(setFiles)
        : api('workflow-metrics', options).then(setMetrics)
      result.catch(report)
      if (tab === 'runs' && selected) api('workflows/' + selected, options).then(setDetail).catch(report)
    }
    refresh()
    const timer = setInterval(refresh, tab === 'runs' ? 3500 : 15000)
    return () => { ctrl.abort(); clearInterval(timer) }
  }, [api, report, tab, selected])

  useEffect(() => {
    if (tab !== 'runs' || kind === 'web_brief') return
    const ctrl = new AbortController()
    const path = kind === 'goal_review' ? 'goals' : 'connectors/accounts'
    api(path, {signal: ctrl.signal}).then(kind === 'goal_review' ? setGoals : setAccounts).catch(report)
    return () => ctrl.abort()
  }, [api, report, kind, tab])

  async function act(fn) {
    setError('')
    setBusy(true)
    try { await fn() } catch (e) { report(e) }
    finally { setBusy(false) }
  }

  function create(event) {
    event.preventDefault()
    const fields = Object.fromEntries(new FormData(event.currentTarget))
    const input = {...fields, kind, summary: fields.summary === 'on'}
    const signature = JSON.stringify(input)
    if (submission.current?.signature !== signature) submission.current = {signature, id: newID()}
    act(async () => {
      const run = await api('workflows', {method: 'POST', body: {...input, id: submission.current.id}})
      submission.current = null
      setSelected(run.id)
      setDetail(run)
      setRuns(await api('workflows'))
    })
  }

  function upload(event) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const input = fields.get('file')
    act(async () => {
      if (!input.size || input.size > 24 * 1024 || !/\.(md|txt)$/i.test(input.name)) {
        setError('请选择不超过 24 KiB 的 UTF-8 文本或 Markdown 文件。')
        return
      }
      let text
      try { text = new TextDecoder('utf-8', {fatal: true}).decode(await input.arrayBuffer()) }
      catch { setError('文件需要使用 UTF-8 编码。'); return }
      const body = {title: input.name, text}
      if (encoder.encode(JSON.stringify(body)).length > 32768) {
        setError('文件编码后的大小超过 32 KiB。')
        return
      }
      await api('knowledge', {method: 'POST', body})
      form.reset()
      setFiles(await api('knowledge'))
    })
  }

  function control(action, useful) {
    act(async () => {
      const run = await api('workflows/' + selected, {method: 'POST', body: {action, useful}})
      setDetail(run)
      setRuns(await api('workflows'))
    })
  }

  return <dialog className="pt-dialog pw-dialog" ref={dialog} onCancel={close} aria-labelledby="pw-title">
    <header className="pt-head"><h2 id="pw-title">工作流</h2><button onClick={close} aria-label="关闭"><X size={19}/></button></header>
    <div className="pt-body pw-body">
      <nav className="pw-tabs" aria-label="工作流功能">
        {Object.entries({runs: '任务', knowledge: '知识库', metrics: '30 天统计'}).map(([key, label]) =>
          <button key={key} aria-pressed={key === tab} onClick={() => {setTab(key); setError('')}}>{label}</button>)}
      </nav>
      {error && <p className="pw-error" role="alert">{error}</p>}
      {tab === 'runs' && <>
        <form className="pw-form pt-item" onSubmit={create}>
          <label>任务场景<select value={kind} onChange={e => {setKind(e.target.value); setError('')}}>
            {Object.entries(kinds).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select></label>
          {kind === 'web_brief' && <label>公开页面<select name="page">
            <option value="go-releases">Go 发布记录</option><option value="go-security">Go 安全文档</option>
          </select></label>}
          {kind === 'goal_review' && <label>目标<select name="goal_id" required>
            <option value="">选择已有目标</option>
            {goals.map(goal => <option key={goal.id} value={goal.id}>{goal.title}</option>)}
          </select></label>}
          {kind === 'inbox_agenda' ? ['gmail', 'calendar'].map(type => {
            const options = accounts.filter(a => a.kind === type)
            return <label key={type}>{type === 'gmail' ? 'Gmail 账号' : '日历账号'}
              <select name={type + '_account'} required defaultValue="">
                <option value="">{options.length ? '选择已连接账号' : '请先连接账号'}</option>
                {options.map(a => <option key={a.id} value={a.id}>{a.email}</option>)}
              </select>
            </label>
          }) : <label>知识库关键词<input name="query" maxLength={80} placeholder="留空使用最近上传的资料"/></label>}
          <label className="pw-inline"><input type="checkbox" name="summary"/>用模型生成摘要</label>
          <button className="pt-primary" disabled={busy}>启动工作流</button>
        </form>
        {!runs.length && <p className="pt-empty">暂无任务</p>}
        {runs.length > 0 && <label className="pw-picker">查看任务<select value={selected} onChange={e => {
          setSelected(e.target.value); setDetail(null)
        }}><option value="">选择任务</option>
          {runs.map(r => <option key={r.id} value={r.id}>{r.title || labels[r.kind]} · {statuses[r.status]} · {new Date(r.created_at).toLocaleString('zh-CN')}</option>)}
        </select></label>}
        {detail && <section className="pt-item">
          <div className="pt-line"><strong>{detail.title || labels[detail.kind]}</strong><b data-status={detail.status}>{statuses[detail.status]}</b></div>
          <ol className="pw-steps">{detail.steps.map(step => <li key={step.name}>
            {steps[step.name]} <small>{step.done ? '完成' : step.running ? '运行中' : problems[step.code] || '等待'}{step.attempts > 1 && ` · 已尝试 ${step.attempts} 次`}</small>
          </li>)}</ol>
          <div className="pt-actions">
            {(actions[detail.status] || []).map(action => <button type="button" className="pt-secondary" key={action} disabled={busy} onClick={() => control(action)}>{actionLabels[action]}</button>)}
          </div>
          {detail.summary && <><h3>模型摘要</h3><p className="pw-text">{detail.summary.text}</p></>}
          {detail.artifacts?.length > 0 && <><h3>来源</h3>
            {detail.artifacts.map((a, i) => <details key={i} className="pw-artifact">
              <summary>{i + 1}. {a.title || '未命名'}</summary>
              {a.source?.startsWith('https://go.dev/') ? <a href={a.source} target="_blank" rel="noreferrer">打开原网页</a>
                : a.source && <small>{a.source}</small>}
              <p className="pw-text">{a.text}</p>
            </details>)}
          </>}
          {detail.usage.calls > 0 && <p>模型调用 {detail.usage.calls} 次 · {detail.usage.tokens} tokens{detail.usage.estimated && '（含估算）'}</p>}
          {detail.status === 'completed' && <div className="pt-actions">
            <button type="button" className="pt-secondary" aria-pressed={detail.useful === true} disabled={busy} onClick={() => control('rate', true)}>有用</button>
            <button type="button" className="pt-secondary" aria-pressed={detail.useful === false} disabled={busy} onClick={() => control('rate', false)}>无用</button>
          </div>}
        </section>}
      </>}
      {tab === 'knowledge' && <>
        <form className="pw-form pt-item" onSubmit={upload}>
          <label>文本或 Markdown（最多 24 KiB）<input type="file" name="file" accept=".txt,.md" required/></label>
          <button className="pt-primary" disabled={busy}>加入知识库</button>
        </form>
        {!files.length && <p className="pt-empty">暂无文件</p>}
        {files.map(f => <div key={f.id} className="pt-item pt-line">
          <button type="button" className="pt-secondary" onClick={() => act(async () => setFile(await api('knowledge/' + f.id)))}>{f.title}</button>
          <button type="button" className="pt-danger" disabled={busy} onClick={() => {
            if (!confirm('从知识库删除这份文件？已生成的任务仍保留来源摘录。')) return
            act(async () => {
              await api('knowledge/' + f.id, {method: 'DELETE'})
              if (file?.id === f.id) setFile(null)
              setFiles(await api('knowledge'))
            })
          }}>删除</button>
        </div>)}
        {file && <section className="pt-item"><strong>{file.title}</strong><pre>{file.text}</pre></section>}
      </>}
      {tab === 'metrics' && <>
        {!metrics.length && <p className="pt-empty">暂无运行数据</p>}
        {metrics.map(m => <section key={m.kind} className="pt-item">
          <strong>{labels[m.kind]}</strong>
          <p>共 {m.total} 次 · 完成 {m.completed} · 失败 {m.failed} · 过期 {m.expired} · 取消 {m.cancelled}</p>
          <p>步骤尝试 {m.attempts} 次 · 重试 {m.retries} 次 · 有用 {m.useful}/{m.rated} 份{m.mean_completed_seconds != null && ` · 平均完成耗时 ${Math.round(m.mean_completed_seconds)} 秒`}</p>
          <p>模型调用 {m.model_calls} 次 · {m.model_tokens} tokens{m.estimated_runs > 0 && `（${m.estimated_runs} 次运行含估算）`}{m.cost_cny != null && ` · ¥${m.cost_cny.toFixed(4)}`}</p>
        </section>)}
      </>}
    </div>
  </dialog>
}
