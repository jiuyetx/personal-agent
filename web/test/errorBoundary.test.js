import { test } from 'node:test'
import assert from 'node:assert/strict'
import React from 'react'
import ErrorBoundary from '../src/ErrorBoundary.js'

test('ErrorBoundary renders children when healthy and reload prompt on chunk error', () => {
  let reloaded = false
  const child = React.createElement('span', null, 'ok')
  const boundary = new ErrorBoundary({ children: child, onReload: () => { reloaded = true } })
  assert.equal(boundary.render(), child)

  boundary.state = ErrorBoundary.getDerivedStateFromError(new Error('Failed to fetch dynamically imported module'))
  const fallback = boundary.render()
  assert.equal(fallback.props.role, 'alert')
  const [message, button] = fallback.props.children
  assert.match(message, /页面已更新/)
  button.props.onClick()
  assert.equal(reloaded, true)
})
