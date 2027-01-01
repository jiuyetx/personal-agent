import React, { useState } from 'react'
import { AlertTriangle, BarChart3, Clock3, Cpu, Gauge, ShieldAlert, TrendingUp, X } from 'lucide-react'
import { count, elapsed, hopCodeLabel, modelHopLabels } from './traceUsage'
import {
  computeTrendGeometry, entryLabel, errorKindLabel, formatBucketRange,
  formatBucketTick, formatPercent, formatTokPerS, stageLabel, tierLabel,
} from './traceMetrics'

function TrendChart({ buckets, bucketSeconds, activeBucket, disabled, onSelectBucket }) {
  const [mode, setMode] = useState('volume')
  const [hovered, setHovered] = useState(null)
  const width = 720
  const height = 148
  const geo = computeTrendGeometry(buckets, mode, width, height)
  const focused = !disabled && hovered != null ? buckets[hovered] : activeBucket
  const stepTick = Math.max(1, Math.ceil((buckets?.length ?? 1) / 6))

  return <section className={'tr-card tr-trend' + (disabled ? ' is-stale' : '')} aria-label="趋势图" aria-busy={disabled || undefined}>
    <div className="tr-card-head">
      <div>
        <h2><TrendingUp size={15} aria-hidden />分桶趋势</h2>
        <small>{disabled ? '正在加载新窗口指标…' : '点击任意时间桶可下钻列表至该时段'}</small>
      </div>
      <div className="tr-seg" role="group" aria-label="趋势图指标切换">
        <button type="button" aria-pressed={mode === 'volume'} onClick={() => setMode('volume')}>请求与错误</button>
        <button type="button" aria-pressed={mode === 'duration'} onClick={() => setMode('duration')}>耗时 P95</button>
        <button type="button" aria-pressed={mode === 'ttft'} onClick={() => setMode('ttft')}>首字 P95</button>
      </div>
    </div>
    <div className="tr-trend-readout" role="status">
      {focused ? <>
        <b>{formatBucketRange(focused.start, focused.end, bucketSeconds)}</b>
        <span>请求 {count(focused.total)}</span>
        <span className={focused.errors > 0 ? 'tr-failed' : ''}>错误 {count(focused.errors)}</span>
        <span>耗时 P95 {focused.p95_duration_us != null ? elapsed(focused.p95_duration_us) : '—'}</span>
        <span>首答 P95 {focused.p95_first_answer_us != null ? elapsed(focused.p95_first_answer_us) : '—'}</span>
        <span>TTFT P95 {focused.p95_ttft_us != null ? elapsed(focused.p95_ttft_us) : '—'}</span>
        {focused.fallback_count > 0 && <span>回退 {focused.fallback_count}</span>}
        {focused.budget_count > 0 && <span>预算拦截 {focused.budget_count}</span>}
      </> : <span>{disabled ? '指标刷新中，请稍候…' : '悬停查看时间桶详情，点击柱条锁定对应时段。'}{!disabled && mode === 'ttft' && ' 绿线：端到端首答 P95 · 紫线：模型 TTFT P95'}</span>}
    </div>
    <div className="tr-chart-wrap">
      <svg viewBox={`0 0 ${width} ${height}`} className="tr-chart-svg" role="img" aria-label="分桶趋势图">
        <line x1="8" y1={geo.padT} x2={width - 8} y2={geo.padT} className="tr-gridline" />
        <line x1="8" y1={geo.padT + geo.plotH / 2} x2={width - 8} y2={geo.padT + geo.plotH / 2} className="tr-gridline" />
        <line x1="8" y1={geo.padT + geo.plotH} x2={width - 8} y2={geo.padT + geo.plotH} className="tr-axisline" />
        {geo.bars.map(bar => {
          const isActive = activeBucket?.start === bar.bucket.start && activeBucket?.end === bar.bucket.end
          const isHover = !disabled && hovered === bar.index
          return <g key={'vis-' + bar.bucket.start} className="tr-chart-visual">
            {(isActive || isHover) && (
              <rect
                x={bar.slotX}
                y={geo.padT - 2}
                width={bar.slotW}
                height={geo.plotH + 4}
                rx="3"
                className={isActive ? 'tr-slot-active' : 'tr-slot-hover'}
              />
            )}
            {mode === 'volume' && bar.totalH > 0 && (
              <rect
                data-bar-bucket={bar.bucket.start}
                x={bar.x}
                y={bar.totalY}
                width={bar.width}
                height={Math.max(2, bar.totalH)}
                rx="3"
                className="tr-bar-total"
              />
            )}
            {mode === 'volume' && bar.errH > 0 && (
              <rect x={bar.x} y={bar.errY} width={bar.width} height={Math.max(2, bar.errH)} rx="3" className="tr-bar-err" />
            )}
            {isActive && (
              <rect
                x={bar.slotX + 1}
                y={geo.padT + geo.plotH - 2}
                width={Math.max(2, bar.slotW - 2)}
                height="2"
                className="tr-slot-underline"
              />
            )}
            {bar.index % stepTick === 0 && (
              <text x={bar.cx} y={height - 3} textAnchor="middle" className="tr-tick">
                {formatBucketTick(bar.bucket.start, bucketSeconds)}
              </text>
            )}
          </g>
        })}
        {mode !== 'volume' && geo.primarySegments.map((pts, i) => (
          <polyline key={'p' + i} fill="none" points={pts} className="tr-line-primary tr-chart-visual" />
        ))}
        {mode === 'ttft' && geo.secondarySegments.map((pts, i) => (
          <polyline key={'s' + i} fill="none" points={pts} className="tr-line-secondary tr-chart-visual" />
        ))}
        {mode !== 'volume' && geo.points.map(pt => (
          <circle key={'cp' + pt.index} cx={pt.x} cy={pt.y} r="3.5" className="tr-dot-primary tr-chart-visual" />
        ))}
        {mode === 'ttft' && geo.secondaryPoints.map(pt => (
          <circle key={'cs' + pt.index} cx={pt.x} cy={pt.y} r="3.5" className="tr-dot-secondary tr-chart-visual" />
        ))}
        {geo.bars.map(bar => {
          const b = bar.bucket
          const isActive = activeBucket?.start === b.start && activeBucket?.end === b.end
          const label = `${formatBucketRange(b.start, b.end, bucketSeconds)}，请求 ${b.total} 条，错误 ${b.errors} 条`
          const activate = () => {
            if (disabled) return
            onSelectBucket(isActive ? null : b)
          }
          return <g
            key={'hit-' + b.start}
            role="button"
            tabIndex={disabled ? -1 : 0}
            aria-label={label}
            aria-pressed={isActive}
            aria-disabled={disabled || undefined}
            data-bucket-start={b.start}
            className={'tr-bucket-hit' + (isActive ? ' is-active' : '') + (disabled ? ' is-disabled' : '')}
            onMouseEnter={() => { if (!disabled) setHovered(bar.index) }}
            onMouseLeave={() => setHovered(null)}
            onFocus={() => { if (!disabled) setHovered(bar.index) }}
            onBlur={() => setHovered(null)}
            onClick={activate}
            onKeyDown={e => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault()
                activate()
              }
            }}
          >
            <rect
              x={bar.slotX}
              y={geo.padT - 2}
              width={bar.slotW}
              height={geo.plotH + 4}
              fill="transparent"
            />
          </g>
        })}
      </svg>
    </div>
  </section>
}

export default function TraceDashboard({
  metrics,
  stale = false,
  activeBucket,
  activeErrorKind,
  activeStage,
  onSelectBucket,
  onSelectErrorKind,
  onSelectStage,
  onOpenTrace,
}) {
  const { meta, overview, buckets = [], breakdowns = {}, slowest = [], recent_errors: recentErrors = [] } = metrics
  const [listTab, setListTab] = useState('slowest')
  const [infraTab, setInfraTab] = useState('hops')
  const dur = overview.duration_us ?? {}
  const firstAns = overview.first_answer_us ?? {}
  const modelTTFT = overview.model_ttft_us ?? {}
  const tokens = overview.tokens ?? {}
  const counted = (overview.ok ?? 0) + (overview.errors ?? 0)
  const excluded = Math.max(0, (overview.completed ?? 0) - counted)
  const successRate = counted > 0 ? overview.ok / counted : null

  return <section className={'tr-dashboard' + (stale ? ' is-stale' : '')} aria-label="全窗口可观测面板" aria-busy={stale || undefined}>
    {(meta.malformed_lines > 0 || (meta.sample_count > 0 && meta.sample_count < 20)) && (
      <div className="tr-alerts" role="status">
        {meta.sample_count > 0 && meta.sample_count < 20 && (
          <span><AlertTriangle size={14} aria-hidden />当前窗口样本较少（{meta.sample_count} 条），分位数波动可能较大。</span>
        )}
        {meta.malformed_lines > 0 && (
          <span className="tr-failed"><AlertTriangle size={14} aria-hidden />读取日志时跳过 {meta.malformed_lines} 行格式异常记录。</span>
        )}
      </div>
    )}

    <section className="tr-kpis" aria-label="全窗口监控总览">
      <div className="tr-kpi">
        <span className="tr-kpi-label">请求与成功率</span>
        <strong>{successRate != null ? formatPercent(successRate) : '—'}</strong>
        <small>总计 {count(overview.total)} · 成功 {count(overview.ok)} · 错误 {count(overview.errors)}</small>
        <small>未完成 {count(overview.incomplete)}{overview.stream_errors > 0 ? ` · 流式断流 ${count(overview.stream_errors)}` : ''}</small>
        {excluded > 0 && <small className="tr-excluded">待审批或已关闭 {count(excluded)} 条，未计入成功率</small>}
      </div>
      <div className="tr-kpi">
        <span className="tr-kpi-label">端到端耗时 · P95</span>
        <strong>{dur.p95 != null ? elapsed(dur.p95) : '—'}</strong>
        <small>P50 {dur.p50 != null ? elapsed(dur.p50) : '—'} · P99 {dur.p99 != null ? elapsed(dur.p99) : '—'}</small>
        <small>最大 {dur.max != null ? elapsed(dur.max) : '—'} · 样本 {count(dur.count)}</small>
      </div>
      <div className="tr-kpi">
        <span className="tr-kpi-label">首字延迟 · P95</span>
        <strong>{firstAns.p95 != null ? elapsed(firstAns.p95) : '—'}</strong>
        <small>端到端首答 · {count(firstAns.count)} 条（覆盖 {formatPercent(firstAns.coverage)}）</small>
        <small>模型 TTFT P95 {modelTTFT.p95 != null ? elapsed(modelTTFT.p95) : '—'} · {count(modelTTFT.count)} 次（{formatPercent(modelTTFT.coverage)}）</small>
      </div>
      <div className="tr-kpi">
        <span className="tr-kpi-label">稳定性与拦截</span>
        <strong>{formatPercent(overview.fallback_rate)}</strong>
        <small>回退 {count(overview.fallback_count)} 条 · 预算拦截 {count(overview.budget_blocked_count)}</small>
        <small>策略拒绝 {count(overview.policy_denied_count)} 条</small>
      </div>
      <div className="tr-kpi tr-kpi-accent">
        <span className="tr-kpi-label">Token 与有效吞吐</span>
        <strong>{count(tokens.total)}</strong>
        <small>输入 {count(tokens.input)} · 输出 {count(tokens.output)}</small>
        <small>实测吞吐 {formatTokPerS(tokens.effective_output_tok_per_s)}{tokens.cost_cny != null ? ` · ¥${tokens.cost_cny.toFixed(4)}${tokens.cost_complete ? '' : '（部分）'}` : ''}</small>
        <small>解码吞吐 {formatTokPerS(tokens.decode_tok_per_s)}</small>
      </div>
    </section>

    {buckets.length > 0 && (
      <TrendChart
        buckets={buckets}
        bucketSeconds={meta.bucket_seconds}
        activeBucket={activeBucket}
        disabled={stale}
        onSelectBucket={onSelectBucket}
      />
    )}

    <section className="tr-diag-grid" aria-label="诊断拆解">
      <div className="tr-card">
        <div className="tr-card-head">
          <h2><ShieldAlert size={15} aria-hidden />异常分类分布</h2>
          {activeErrorKind && (
            <button type="button" className="tr-clear-mini" onClick={() => onSelectErrorKind('')}>
              <X size={13} />清除筛选
            </button>
          )}
        </div>
        {breakdowns.errors?.length ? (
          <ul className="tr-bar-list">
            {breakdowns.errors.map(item => {
              const active = activeErrorKind === item.kind
              return <li key={item.kind}>
                <button
                  type="button"
                  className={'tr-row-btn' + (active ? ' is-active' : '')}
                  aria-pressed={active}
                  onClick={() => onSelectErrorKind(active ? '' : item.kind)}
                >
                  <span className="tr-row-main">
                    <b>{errorKindLabel(item.kind)}</b>
                    <code>{item.kind}</code>
                  </span>
                  <span className="tr-row-metric">
                    <strong>{count(item.count)}</strong>
                    <small>{formatPercent(item.share)}</small>
                  </span>
                  <span className="tr-share-bar" aria-hidden>
                    <i style={{ width: Math.max(4, Math.round(item.share * 100)) + '%' }} />
                  </span>
                </button>
              </li>
            })}
          </ul>
        ) : <p className="tr-card-empty">当前窗口无异常记录。</p>}
      </div>

      <div className="tr-card">
        <div className="tr-card-head">
          <h2><Gauge size={15} aria-hidden />阶段与工具 P95</h2>
          {activeStage && (
            <button type="button" className="tr-clear-mini" onClick={() => onSelectStage('')}>
              <X size={13} />清除筛选
            </button>
          )}
        </div>
        {breakdowns.stages?.length ? (
          <div className="tr-table-wrap">
            <table className="tr-table">
              <thead>
                <tr><th>阶段</th><th>次数</th><th>错误率</th><th>P50</th><th>P95</th></tr>
              </thead>
              <tbody>
                {breakdowns.stages.slice(0, 10).map(item => {
                  const active = activeStage === item.stage
                  return <tr key={item.stage} className={active ? 'is-active' : ''}>
                    <td>
                      <button
                        type="button"
                        className="tr-link-btn"
                        aria-pressed={active}
                        onClick={() => onSelectStage(active ? '' : item.stage)}
                      >
                        {stageLabel(item.stage)}
                      </button>
                    </td>
                    <td>{count(item.count)}</td>
                    <td className={item.error_count > 0 ? 'tr-failed' : ''}>{formatPercent(item.error_rate)}</td>
                    <td>{item.p50_us != null ? elapsed(item.p50_us) : '—'}</td>
                    <td><b>{item.p95_us != null ? elapsed(item.p95_us) : '—'}</b></td>
                  </tr>
                })}
              </tbody>
            </table>
          </div>
        ) : <p className="tr-card-empty">暂无阶段耗时样本。</p>}
      </div>

      <div className="tr-card">
        <div className="tr-card-head">
          <h2><Cpu size={15} aria-hidden />模型与中继健康</h2>
          <div className="tr-seg" role="group" aria-label="模型与中继视角">
            <button type="button" aria-pressed={infraTab === 'hops'} onClick={() => setInfraTab('hops')}>中继跳点</button>
            <button type="button" aria-pressed={infraTab === 'tiers'} onClick={() => setInfraTab('tiers')}>模型层级</button>
            <button type="button" aria-pressed={infraTab === 'entries'} onClick={() => setInfraTab('entries')}>入口分布</button>
          </div>
        </div>
        {infraTab === 'hops' && (
          <div className="tr-table-wrap">
            <table className="tr-table">
              <thead>
                <tr><th>跳点</th><th>调用</th><th>失败</th><th>P95</th><th>Top 错误码</th></tr>
              </thead>
              <tbody>
                {(breakdowns.relay_hops ?? []).map(item => (
                  <tr key={item.hop}>
                    <td><b>{modelHopLabels[item.hop] ?? item.hop}</b></td>
                    <td>{count(item.calls)}</td>
                    <td className={item.error_count > 0 ? 'tr-failed' : ''}>
                      {count(item.error_count)}{item.calls > 0 ? ` (${formatPercent(item.error_rate)})` : ''}
                    </td>
                    <td>{item.p95_duration_us != null ? elapsed(item.p95_duration_us) : '—'}</td>
                    <td>
                      {item.top_codes?.length
                        ? item.top_codes.slice(0, 2).map(c => `${hopCodeLabel(c.code)} ×${c.count}`).join(' · ')
                        : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {infraTab === 'tiers' && (
          breakdowns.tiers?.length ? (
            <div className="tr-table-wrap">
              <table className="tr-table">
                <thead>
                  <tr><th>层级</th><th>调用</th><th>错误率</th><th>耗时 P95</th><th>TTFT P95</th><th>回退</th></tr>
                </thead>
                <tbody>
                  {breakdowns.tiers.map(item => (
                    <tr key={item.tier}>
                      <td><b>{tierLabel(item.tier)}</b></td>
                      <td>{count(item.calls)}</td>
                      <td className={item.error_count > 0 ? 'tr-failed' : ''}>{formatPercent(item.error_rate)}</td>
                      <td>{item.p95_duration_us != null ? elapsed(item.p95_duration_us) : '—'}</td>
                      <td>{item.p95_ttft_us != null ? elapsed(item.p95_ttft_us) : '—'}</td>
                      <td>{count(item.fallback_count)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : <p className="tr-card-empty">暂无模型调用记录。</p>
        )}
        {infraTab === 'entries' && (
          breakdowns.entries?.length ? (
            <div className="tr-table-wrap">
              <table className="tr-table">
                <thead>
                  <tr><th>入口</th><th>请求</th><th>错误</th><th>错误率</th><th>耗时 P95</th></tr>
                </thead>
                <tbody>
                  {breakdowns.entries.map(item => (
                    <tr key={item.entry}>
                      <td><b>{entryLabel(item.entry)}</b></td>
                      <td>{count(item.total)}</td>
                      <td className={item.errors > 0 ? 'tr-failed' : ''}>{count(item.errors)}</td>
                      <td className={item.errors > 0 ? 'tr-failed' : ''}>{formatPercent(item.error_rate)}</td>
                      <td>{item.p95_duration_us != null ? elapsed(item.p95_duration_us) : '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : <p className="tr-card-empty">暂无入口记录。</p>
        )}
      </div>

      <div className="tr-card">
        <div className="tr-card-head">
          <h2>{listTab === 'slowest' ? <Clock3 size={15} aria-hidden /> : <BarChart3 size={15} aria-hidden />}快速定位</h2>
          <div className="tr-seg" role="group" aria-label="快速定位列表切换">
            <button type="button" aria-pressed={listTab === 'slowest'} onClick={() => setListTab('slowest')}>
              最慢 Top ({slowest.length})
            </button>
            <button type="button" aria-pressed={listTab === 'errors'} onClick={() => setListTab('errors')}>
              最近失败 ({recentErrors.length})
            </button>
          </div>
        </div>
        {listTab === 'slowest' ? (
          slowest.length ? (
            <ul className="tr-quick-list">
              {slowest.map(item => (
                <li key={item.trace_id}>
                  <button type="button" className="tr-row-btn" onClick={() => onOpenTrace(item.trace_id)}>
                    <span className="tr-row-main">
                      <code>{item.trace_id.slice(0, 8)}…{item.trace_id.slice(-4)}</code>
                      <small>{entryLabel(item.entry)}{item.slowest_stage ? ' · ' + stageLabel(item.slowest_stage) : ''}</small>
                    </span>
                    <span className="tr-row-metric">
                      <strong>{elapsed(item.duration_us)}</strong>
                      <small>{item.first_answer_us > 0 ? '首答 ' + elapsed(item.first_answer_us) : item.max_ttft_us > 0 ? 'TTFT ' + elapsed(item.max_ttft_us) : 'HTTP ' + item.status}</small>
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          ) : <p className="tr-card-empty">暂无已完成请求。</p>
        ) : (
          recentErrors.length ? (
            <ul className="tr-quick-list">
              {recentErrors.map(item => (
                <li key={item.trace_id}>
                  <button type="button" className="tr-row-btn" onClick={() => onOpenTrace(item.trace_id)}>
                    <span className="tr-row-main">
                      <b className="tr-failed">{errorKindLabel(item.error_kind)}</b>
                      <small><code>{item.trace_id.slice(0, 8)}…</code> · {entryLabel(item.entry)}{item.failed_stage ? ' · ' + stageLabel(item.failed_stage) : ''}</small>
                    </span>
                    <span className="tr-row-metric">
                      <strong>HTTP {item.status}</strong>
                      <small>{elapsed(item.duration_us)}</small>
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          ) : <p className="tr-card-empty">当前窗口无失败请求。</p>
        )}
      </div>
    </section>
  </section>
}
