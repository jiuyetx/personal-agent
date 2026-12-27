import {test} from 'node:test'
import assert from 'node:assert/strict'
import {outcome, decisionLabel, eventLabel, timeline, hasRetry, hasCompensation} from '../src/traceActivity.js'
import {usageFor} from '../src/traceUsage.js'

test('task result is independent of HTTP transport and does not imply model usage', () => {
  const task = {status:200,task_action:'approve',task_status:'failed'}
  assert.equal(outcome(task), 'failed')
  assert.equal(outcome({...task,task_status:'cancelled'}), 'closed')
  assert.equal(outcome({...task,task_status:'pending'}), 'approval')
  assert.equal(outcome({...task,task_status:'completed',status:503}), 'failed')
  assert.equal(usageFor([task,{model_calls:[{input_tokens:7,output_tokens:11}]}]).missing,0)
  assert.equal(usageFor([task]).total,null)
})

test('lifecycle events are not counted twice and unrecognized free text is never echoed', () => {
  const data = {spans:[{stage:'task.verify',offset_us:10,duration_us:50}],
    task_events:[{kind:'retry'},{kind:'compensated'}],
    policy_decisions:[{effect:'deny',offset_us:5,duration_us:2}]}
  assert.equal(hasRetry(data),true)
  assert.equal(hasCompensation(data),true)
  assert.deepEqual(timeline(data).map(e => e.stage), ['policy','task.verify'])
  assert.equal(data.spans.length,1)
  assert.equal(decisionLabel({tool:'private',reason:'private'}), '未知工具 · 未记录原因')
  assert.equal(eventLabel({kind:'private',code:'private'}), '未知事件 · 未知结果')
})
