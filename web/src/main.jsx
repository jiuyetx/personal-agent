import React, { lazy, Suspense, useEffect, useState, useRef, useCallback } from 'react'
import { createRoot } from 'react-dom/client'
import { LoaderCircle, ShieldCheck } from 'lucide-react'
import './style.css'
import { request } from './api'
import ErrorBoundary from './ErrorBoundary'

const Chat = lazy(() => import('./Chat'))
const Trace = lazy(() => import('./Trace'))

const tracePage = /^\/trace\/?$/.test(location.pathname)
document.title = (tracePage ? '请求链路' : '聊天') + ' · Personal Agent'

function SignIn({ mode, onRetry, onLogout }) {
  const locked = mode === 'locked'
  const denied = mode === 'denied'
  return (
    <main className="pa-login">
      <div className="pa-landing-art" aria-hidden="true" />
      <div className="pa-logo"><img alt="" width="34" src="/mark.svg" />Personal Agent</div>
      <section>
        <h1>{locked ? '暂时无法验证登录' : denied ? '仅限运维人员访问' : tracePage ? '查看请求链路' : '从一次对话开始'}</h1>
        <p>{locked ? '请确认网络连接，稍后重试。' : denied ? '当前账号没有查看请求链路的权限。' : tracePage ? '使用已获得运维权限的 GitHub 账号登录' : '一起梳理想法、探索问题，或写下新的计划。'}</p>
        {locked ? <button onClick={onRetry}>重新连接</button> : denied ? <><a href="/chat">返回聊天</a><button className="pa-plain" onClick={onLogout}>退出登录</button></> :
          <a href={tracePage ? '/auth/github?next=trace' : '/auth/github'}>
            <svg width="21" height="21" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
              <path d="M12 .5A11.8 11.8 0 0 0 8.27 23.49c.6.11.81-.26.81-.57v-2.2c-3.32.72-4.02-1.4-4.02-1.4-.54-1.39-1.33-1.76-1.33-1.76-1.09-.75.09-.73.09-.73 1.2.09 1.83 1.24 1.83 1.24 1.07 1.85 2.81 1.31 3.5 1 .1-.78.42-1.31.76-1.61-2.65-.3-5.44-1.32-5.44-5.87 0-1.3.47-2.36 1.24-3.2-.12-.3-.54-1.52.12-3.16 0 0 1.01-.32 3.29 1.22a11.6 11.6 0 0 1 5.99 0c2.28-1.54 3.29-1.22 3.29-1.22.66 1.64.24 2.86.12 3.16.77.84 1.24 1.9 1.24 3.2 0 4.56-2.8 5.56-5.46 5.86.43.37.81 1.1.81 2.22v3.45c0 .31.21.68.82.57A11.8 11.8 0 0 0 12 .5Z" />
            </svg>
            使用 GitHub 登录
          </a>}
        {!mode && !tracePage && <small><ShieldCheck size={15}/> 对话按账号隔离，内容加密保存</small>}
      </section>
    </main>
  )
}

// A new session key remounts the entire account subtree. No transcripts,
// drafts, credentials or session identifiers are placed in browser storage.
function App() {
  const [session, setSession] = useState()
  const [checking, setChecking] = useState(true)
  const [logoutFailed, setLogoutFailed] = useState(false)
  const channel = useRef(null)
  const pending = useRef(null)
  const loggingOut = useRef(false)
  const verify = useCallback(async () => {
    if (loggingOut.current) return
    pending.current?.abort()
    const controller = new AbortController()
    pending.current = controller
    setChecking(true)
    try {
      const response = await request('/v1/session', null, { signal: controller.signal })
      const next = await response.json()
      if (!next.session_id || typeof next.session_id !== 'string') throw new Error()
      if (!controller.signal.aborted) {
        setSession(previous => previous?.session_id === next.session_id && previous.operator === next.operator ? previous : next)
      }
    } catch (error) {
      if (!controller.signal.aborted) setSession(error.status === 401 ? null : 'locked')
    } finally {
      if (!controller.signal.aborted) setChecking(false)
    }
  }, [])

  const logout = useCallback(async () => {
    loggingOut.current = true
    pending.current?.abort()
    setSession(null)
    setChecking(true)
    setLogoutFailed(false)
    try {
      await request('/auth/logout', session, { method: 'POST' })
    } catch (error) {
      if (error.status !== 401) setLogoutFailed(true)
    } finally {
      loggingOut.current = false
      setChecking(false)
      channel.current?.postMessage('logout')
    }
  }, [session])

  useEffect(() => {
    const onPageShow = event => { if (event.persisted) verify() }
    const onVisibility = () => {
      if (document.hidden) setChecking(true)
      else verify()
    }
    const invalidate = event => {
      if (event.data === 'logout') setSession(null)
      verify()
    }
    if (typeof BroadcastChannel !== 'undefined') {
      channel.current = new BroadcastChannel('pa-session')
      channel.current.onmessage = invalidate
      channel.current.postMessage('refresh')
    }
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('pageshow', onPageShow)
    window.addEventListener('focus', verify)
    verify()
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('pageshow', onPageShow)
      window.removeEventListener('focus', verify)
      pending.current?.abort()
      channel.current?.close()
    }
  }, [verify])

  const onUnauthorized = useCallback(() => { setSession(null); verify() }, [verify])
  const Page = tracePage ? Trace : Chat
  return (
    <>
      {checking && <div className="pa-checking" role="status"><LoaderCircle className="pa-spin" />正在验证登录</div>}
      <div hidden={checking}>
        {logoutFailed && <div className="pa-warning" role="alert">未能确认退出登录，请检查网络后重新退出。<button onClick={() => { setLogoutFailed(false); verify() }}>检查登录状态</button></div>}
        {session?.session_id && (!tracePage || session.operator) ?
          <ErrorBoundary key={session.session_id + '-boundary'}>
            <Suspense fallback={<div className="pa-checking" role="status"><LoaderCircle className="pa-spin" />正在加载页面</div>}>
              <Page key={session.session_id} session={session} onLogout={logout} onUnauthorized={onUnauthorized} />
            </Suspense>
          </ErrorBoundary> :
          <SignIn mode={session === 'locked' ? 'locked' : session ? 'denied' : null} onRetry={verify} onLogout={logout} />}
      </div>
    </>
  )
}

createRoot(document.getElementById('root')).render(<App />)
