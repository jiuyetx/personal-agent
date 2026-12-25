import React, { memo } from 'react'
import { common, createLowlight } from 'lowlight'
import 'highlight.js/styles/github-dark.css'

const highlighter = createLowlight(common)
highlighter.registerAlias({ bash: ['zsh'], xml: ['vue'], javascript: ['jsx'], typescript: ['tsx'] })

// Only turn syntax tokens into spans. Code and raw HTML stay text nodes.
function render(nodes) {
  return nodes.map((node, index) => node.type === 'text' ? node.value :
    <span key={index} className={node.properties.className?.join(' ')}>{render(node.children)}</span>)
}

export default memo(function Highlighted({ source, language }) {
  try {
    if (highlighter.registered(language)) return render(highlighter.highlight(language, source).children)
  } catch {
    // Malformed or unknown grammars must never hide the original source.
  }
  return source
})
