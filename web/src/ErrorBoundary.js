import React from 'react'

// Catch lazy chunk load failures (e.g. stale asset hashes after deploy) or
// unexpected subtree errors so users see a clean reload action instead of a
// blank screen. Written with React.createElement so node:test can import it
// directly without a JSX loader.
export default class ErrorBoundary extends React.Component {
  constructor(props) {
    super(props)
    this.state = { failed: false }
  }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  render() {
    if (!this.state.failed) return this.props.children
    const reload = this.props.onReload ?? (() => location.reload())
    return React.createElement(
      'div',
      { className: 'pa-warning', role: 'alert' },
      this.props.message || '页面已更新，请刷新后重试。',
      React.createElement('button', { type: 'button', onClick: reload }, '刷新页面'),
    )
  }
}
