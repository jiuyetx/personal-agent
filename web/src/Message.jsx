import React, { lazy, memo, Suspense, useEffect, useRef, useState } from 'react'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Check, Clipboard, Image, Maximize2, WrapText, X } from 'lucide-react'
import './Message.css'

const Highlighted = lazy(() => import('./Highlighted'))
const plugins = [remarkGfm]
const imageFile = /\.(?:avif|gif|jpe?g|png|webp)$/i
const inlineImage = /^data:image\/(?:png|gif|jpe?g|webp|avif);base64,[a-z0-9+/]+={0,2}$/i

function safeURL(value, key) {
  if (key === 'src' && inlineImage.test(value)) return value
  try {
    const url = new URL(value, location.origin)
    if (url.username || url.password) return ''
    if (url.origin === location.origin) {
      if (key === 'src' && !['/mark.svg', '/lake.svg'].includes(url.pathname)) return ''
      return url.href
    }
    if (url.protocol === 'https:' && /^https:\/\//i.test(value)) return url.href
  } catch { /* render the label only */ }
  return ''
}

function Photo({ src, alt }) {
  const url = src && !src.startsWith('data:') ? new URL(src) : null
  const [loaded, setLoaded] = useState(!url || url.origin === location.origin)
  const [failed, setFailed] = useState(false)
  const preview = useRef(null)
  const label = alt || '图片'

  if (!src) return <span className="pa-image-error">图片地址不受支持 · {label}</span>
  if (failed) return <span className="pa-image-error">{label} · 加载失败
    <button onClick={() => setFailed(false)}>重试</button>
  </span>
  if (!loaded) return <button className="pa-load-image" onClick={() => setLoaded(true)}>
    <Image size={18}/><span>加载外部图片 · {url.host}<small>{label}</small></span>
  </button>
  return <span className="pa-image">
    <button className="pa-thumb" aria-label={'放大图片 · ' + label} onClick={() => preview.current.showModal()}>
      <img src={src} alt={label} decoding="async" referrerPolicy="no-referrer" onError={() => setFailed(true)}/>
      <Maximize2 size={18}/>
    </button>
    <dialog className="pa-image-view" ref={preview} aria-label={label} onClick={event => {
      if (event.target === preview.current) preview.current.close()
    }}>
      <button aria-label="关闭图片" onClick={() => preview.current.close()}><X size={20}/></button>
      <img src={src} alt={label} referrerPolicy="no-referrer"/>
    </dialog>
  </span>
}

function CodeBlock({ node }) {
  const [wrapped, setWrapped] = useState(false)
  const [copy, setCopy] = useState('')
  useEffect(() => {
    if (!copy) return
    const timer = setTimeout(() => setCopy(''), 1800)
    return () => clearTimeout(timer)
  }, [copy])

  const code = node.children[0]
  const source = code.children[0]?.value?.replace(/\n$/, '') ?? ''
  const lang = code.properties.className?.find(name => name.startsWith('language-'))?.slice(9).toLowerCase()
  const language = /^[a-z0-9_+#.-]{1,30}$/.test(lang || '') ? lang : 'text'
  async function copySource() {
    try { await navigator.clipboard.writeText(source); setCopy('已复制') }
    catch { setCopy('复制失败') }
  }
  return <div className="pa-code">
    <div className="pa-code-tools">
      <span>{language}</span>
      <button title="切换自动换行" aria-pressed={wrapped} onClick={() => setWrapped(!wrapped)}><WrapText size={15}/>换行</button>
      <button onClick={copySource}>{copy === '已复制' ? <Check size={15}/> : <Clipboard size={15}/>}{copy || '复制代码'}</button>
    </div>
    <pre className={wrapped ? 'pa-wrap' : ''} tabIndex={0}><code className="hljs">
      {language === 'text' ? source : <Suspense fallback={source}><Highlighted language={language} source={source}/></Suspense>}
    </code></pre>
  </div>
}

const components = {
  pre: CodeBlock,
  img: ({ src, alt }) => <Photo key={src} src={src} alt={alt}/>,
  a: ({ href, children, node }) => {
    // Linked thumbnails should not put a button inside an external anchor.
    if (!href || node.children.some(child => child.tagName === 'img')) return <>{children}</>
    const url = new URL(href)
    if (imageFile.test(url.pathname) && url.protocol === 'https:' && url.origin !== location.origin) {
      return <Photo key={href} src={href} alt={typeof children === 'string' && children !== href ? children : '图片'}/>
    }
    return <a href={href} target="_blank" rel="noreferrer noopener">{children}</a>
  },
  table: ({ children }) => <div className="pa-table"><table>{children}</table></div>,
}

export default memo(function Message({ text }) {
  return <div className="pa-message">
    <Markdown remarkPlugins={plugins} components={components} urlTransform={safeURL}>{text}</Markdown>
  </div>
})
