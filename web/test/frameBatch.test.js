import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createFrameBatcher } from '../src/frameBatch.js'

test('frameBatcher coalesces multiple rapid deltas into one animation frame commit', () => {
  const committed = []
  const queue = []
  let nextId = 1
  const cancelled = []
  const batcher = createFrameBatcher(value => committed.push(value), {
    schedule: fn => {
      const id = nextId++
      queue.push({ id, fn })
      return id
    },
    cancel: id => cancelled.push(id),
  })

  // Immediate first-paint push commits synchronously without waiting for rAF.
  batcher.push('首字', true)
  assert.deepEqual(committed, ['首字'])
  assert.equal(queue.length, 0)

  // Multiple rapid deltas inside one frame coalesce to a single scheduled callback.
  batcher.push('首字+1')
  batcher.push('首字+1+2')
  batcher.push('首字+1+2+3')
  assert.equal(queue.length, 1)
  assert.deepEqual(committed, ['首字'])

  queue.shift().fn()
  assert.deepEqual(committed, ['首字', '首字+1+2+3'])

  // Flush commits pending state synchronously and cancels queued frame.
  batcher.push('首字+1+2+3+终')
  assert.equal(queue.length, 1)
  batcher.flush()
  assert.deepEqual(committed, ['首字', '首字+1+2+3', '首字+1+2+3+终'])
  assert.equal(cancelled.length, 1)

  // Cancel drops any pending frame cleanly (e.g. unmount or abort).
  batcher.push('dropped')
  batcher.cancel()
  batcher.flush()
  assert.deepEqual(committed, ['首字', '首字+1+2+3', '首字+1+2+3+终'])
})
