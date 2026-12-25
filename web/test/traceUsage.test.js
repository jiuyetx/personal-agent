import { test } from 'node:test'
import assert from 'node:assert/strict'
import { usageFor, usageLabel } from '../src/traceUsage.js'

test('sums attempts once and distinguishes blocked requests from missing usage', () => {
  const blocked = { failure: 'budget', input_tokens: 900, output_tokens: 0 }
  const fast = { estimated: true, input_tokens: 11, output_tokens: 0, failure: 'not_ready' }
  const main = { fallback: true, input_tokens: 37, output_tokens: 31 }
  const usage = usageFor([{ model_calls: [fast, main] }, {model_calls:[blocked]}, {}])
  assert.deepEqual(usage, {
    calls: [fast, main], input: 48, output: 31, total: 79,
    estimated: 1, blocked: 1, missing: 1,
  })
  assert.match(usageLabel(usage), /部分记录缺失/)
  assert.equal(usageFor([{model_calls:[blocked]}]).total, 0)
  assert.equal(usageFor([{}]).total, null)
  assert.equal(usageFor([{model_calls:[{input_tokens:20}]}]).total, null)
})
