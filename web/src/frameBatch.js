// Coalesce high-frequency streaming updates to at most one commit per animation
// frame, while allowing immediate flush on first paint, completion, error or
// cancellation.
export function createFrameBatcher(commit, {
  schedule = typeof requestAnimationFrame === 'function'
    ? fn => requestAnimationFrame(fn)
    : fn => setTimeout(fn, 16),
  cancel = typeof cancelAnimationFrame === 'function'
    ? id => cancelAnimationFrame(id)
    : id => clearTimeout(id),
} = {}) {
  let frameId = null
  let pending = false
  let latest

  const run = () => {
    frameId = null
    if (!pending) return
    pending = false
    const value = latest
    latest = undefined
    commit(value)
  }

  return {
    push(value, immediate = false) {
      latest = value
      pending = true
      if (immediate) {
        if (frameId !== null) {
          cancel(frameId)
          frameId = null
        }
        run()
        return
      }
      if (frameId === null) {
        frameId = schedule(run)
      }
    },
    flush() {
      if (frameId !== null) {
        cancel(frameId)
        frameId = null
      }
      run()
    },
    cancel() {
      if (frameId !== null) {
        cancel(frameId)
        frameId = null
      }
      pending = false
      latest = undefined
    },
  }
}
