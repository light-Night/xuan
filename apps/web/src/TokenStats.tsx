import { useCallback, useEffect, useMemo, useState } from 'react'
import { BarChart3, Calendar, Cloud, Cpu, LoaderCircle, RefreshCw } from 'lucide-react'
import {
  errorText, formatCompactTokens, formatTokens,
  type Client, type Session, type TokenStats as TokenStatsData,
} from './api'
import { ErrorNote } from './Shared'

type RangePreset = 'today' | '7d' | '30d' | 'all' | 'custom'

const providerLabels: Record<string, string> = {
  ollama: 'Ollama',
  openai: 'OpenAI 兼容',
  anthropic: 'Anthropic',
  gemini: 'Gemini',
}

function toDateInput(d: Date) {
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

function startOfLocalDayMs(dateStr: string): number {
  const [y, m, d] = dateStr.split('-').map(Number)
  if (!y || !m || !d) return 0
  return new Date(y, m - 1, d, 0, 0, 0, 0).getTime()
}

function endOfLocalDayMs(dateStr: string): number {
  const [y, m, d] = dateStr.split('-').map(Number)
  if (!y || !m || !d) return 0
  return new Date(y, m - 1, d, 23, 59, 59, 999).getTime()
}

function presetBounds(preset: RangePreset, startDate: string, endDate: string): { from?: number; to?: number } {
  const now = new Date()
  if (preset === 'all') return {}
  if (preset === 'today') {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0).getTime()
    return { from: start, to: now.getTime() }
  }
  if (preset === '7d' || preset === '30d') {
    const days = preset === '7d' ? 6 : 29
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate() - days, 0, 0, 0, 0).getTime()
    return { from: start, to: now.getTime() }
  }
  const from = startDate ? startOfLocalDayMs(startDate) : undefined
  const to = endDate ? endOfLocalDayMs(endDate) : undefined
  return { from: from || undefined, to: to || undefined }
}

export function TokenStats({ api, session }: { api: Client; session: Session }) {
  const todayStr = useMemo(() => toDateInput(new Date()), [])
  const weekAgoStr = useMemo(() => {
    const d = new Date()
    d.setDate(d.getDate() - 6)
    return toDateInput(d)
  }, [])

  const [preset, setPreset] = useState<RangePreset>('7d')
  const [startDate, setStartDate] = useState(weekAgoStr)
  const [endDate, setEndDate] = useState(todayStr)
  const [modelId, setModelId] = useState('')
  const [data, setData] = useState<TokenStatsData>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [reloadTick, setReloadTick] = useState(0)

  const invalidCustom = preset === 'custom' && !!startDate && !!endDate && startDate > endDate

  const fetchStats = useCallback(() => {
    if (invalidCustom) {
      setError('开始日期不能晚于结束日期。')
      setLoading(false)
      return () => {}
    }
    let active = true
    setLoading(true)
    setError('')
    const params = new URLSearchParams()
    const { from, to } = presetBounds(preset, startDate, endDate)
    if (from) params.set('from', String(from))
    if (to) params.set('to', String(to))
    if (modelId) params.set('model', modelId)
    params.set('tzOffset', String(new Date().getTimezoneOffset()))
    api<TokenStatsData>(`stats/tokens?${params.toString()}`)
      .then(res => {
        if (!active) return
        setData(res)
        setLoading(false)
      })
      .catch(e => {
        if (!active) return
        setError(errorText(e))
        setLoading(false)
      })
    return () => { active = false }
  }, [api, preset, startDate, endDate, modelId, invalidCustom])

  useEffect(() => fetchStats(), [fetchStats, reloadTick])

  const modelOptions = useMemo(() => {
    const map = new Map<string, { id: string; label: string }>()
    for (const m of session.models) {
      map.set(m.id, { id: m.id, label: `${m.name || m.model} (${m.model})` })
    }
    for (const m of data?.models ?? []) {
      if (!map.has(m.modelId)) {
        map.set(m.modelId, { id: m.modelId, label: `${m.modelName || m.model} (${m.model})` })
      }
    }
    return Array.from(map.values())
  }, [session.models, data?.models])

  const maxDaily = useMemo(() => {
    let max = 0
    for (const d of data?.daily ?? []) {
      if (d.totalTokens > max) max = d.totalTokens
    }
    return max
  }, [data?.daily])

  const summary = data?.summary ?? { promptTokens: 0, completionTokens: 0, totalTokens: 0, requests: 0, estimatedRequests: 0 }

  return <div className="token-stats stack" data-testid="token-stats">
    <div className="row apart">
      <div>
        <h3>Token 统计</h3>
        <p className="hint">按时间范围与模型查看输入、输出及总 Token 消耗。</p>
      </div>
      <button type="button" className="icon" aria-label="刷新统计" title="刷新" disabled={loading}
        onClick={() => setReloadTick(n => n + 1)}>
        <RefreshCw className={loading ? 'spin' : ''} />
      </button>
    </div>

    <div className="stats-toolbar">
      <div className="filter-pills" role="tablist" aria-label="统计时间段">
        {([
          ['today', '今日'],
          ['7d', '近 7 天'],
          ['30d', '近 30 天'],
          ['all', '全部'],
          ['custom', '自定义'],
        ] as [RangePreset, string][]).map(([key, label]) => (
          <button key={key} type="button" role="tab" aria-selected={preset === key}
            onClick={() => setPreset(key)}>{label}</button>
        ))}
      </div>

      <select className="stats-model-select" aria-label="筛选模型" data-testid="stats-model-filter"
        value={modelId} onChange={e => setModelId(e.target.value)}>
        <option value="">全部模型</option>
        {modelOptions.map(m => <option key={m.id} value={m.id}>{m.label}</option>)}
      </select>
    </div>

    {preset === 'custom' && <div className="stats-dates">
      <label><Calendar />开始日期
        <input type="date" aria-label="开始日期" value={startDate} max={todayStr}
          onChange={e => setStartDate(e.target.value)} />
      </label>
      <label><Calendar />结束日期
        <input type="date" aria-label="结束日期" value={endDate} max={todayStr}
          onChange={e => setEndDate(e.target.value)} />
      </label>
    </div>}

    <ErrorNote message={error} />

    {loading && !data ? (
      <p className="pending"><LoaderCircle className="spin" />正在加载 Token 统计…</p>
    ) : (
      <>
        <div className="stats-cards">
          <article className="stats-card accent">
            <span>总 Token 用量</span>
            <strong data-testid="stats-total">{formatTokens(summary.totalTokens)}</strong>
          </article>
          <article className="stats-card">
            <span>输入 Token</span>
            <strong data-testid="stats-prompt">{formatTokens(summary.promptTokens)}</strong>
          </article>
          <article className="stats-card">
            <span>输出 Token</span>
            <strong data-testid="stats-completion">{formatTokens(summary.completionTokens)}</strong>
          </article>
          <article className="stats-card">
            <span>调用次数</span>
            <strong data-testid="stats-requests">{formatTokens(summary.requests)}</strong>
          </article>
        </div>

        <section className="stats-section">
          <h4><BarChart3 />按模型分布</h4>
          {!(data?.byModel.length) ? (
            <p className="hint stats-empty">该时间段内暂无 Token 消耗记录。</p>
          ) : (
            <div className="stats-model-list">
              {data.byModel.map(item => {
                const share = summary.totalTokens > 0 ? (item.totalTokens / summary.totalTokens) * 100 : 0
                const promptRatio = item.totalTokens > 0 ? (item.promptTokens / item.totalTokens) * 100 : 0
                return <article key={`${item.modelId}-${item.model}`} className="stats-model-row"
                  onClick={() => setModelId(cur => cur === item.modelId ? '' : item.modelId)}
                  title={modelId === item.modelId ? '点击查看全部模型' : '点击仅查看此模型'}>
                  <div className="row apart">
                    <div className="stats-model-head">
                      {item.local ? <Cpu /> : <Cloud />}
                      <strong className="truncate">{item.modelName || item.model}</strong>
                      <small>{providerLabels[item.provider] || item.provider} · {item.model}</small>
                    </div>
                    <div className="stats-model-total">
                      <strong>{formatTokens(item.totalTokens)}</strong>
                      <small>{share.toFixed(1)}% · {item.requests} 次</small>
                    </div>
                  </div>
                  <div className="stats-bar-track" aria-hidden="true">
                    <div className="stats-bar-fill" style={{ width: `${Math.max(share, 2)}%` }}>
                      <span className="stats-bar-prompt" style={{ width: `${promptRatio}%` }} />
                      <span className="stats-bar-completion" style={{ width: `${100 - promptRatio}%` }} />
                    </div>
                  </div>
                  <div className="stats-model-sub">
                    <span>输入 {formatTokens(item.promptTokens)}</span>
                    <span>输出 {formatTokens(item.completionTokens)}</span>
                  </div>
                </article>
              })}
            </div>
          )}
        </section>

        {!!data?.daily.length && (
          <section className="stats-section">
            <div className="row apart">
              <h4>每日用量趋势</h4>
              <div className="stats-legend">
                <span><i className="prompt" />输入</span>
                <span><i className="completion" />输出</span>
              </div>
            </div>
            <div className="stats-chart" role="list" aria-label="每日 Token 用量">
              {data.daily.map(day => {
                const heightPct = maxDaily > 0 ? Math.max((day.totalTokens / maxDaily) * 100, 4) : 0
                const promptPct = day.totalTokens > 0 ? (day.promptTokens / day.totalTokens) * 100 : 0
                const shortDate = day.date.slice(5)
                return <div key={day.date} className="stats-day" role="listitem"
                  title={`${day.date}：总计 ${formatTokens(day.totalTokens)}（输入 ${formatTokens(day.promptTokens)}，输出 ${formatTokens(day.completionTokens)}，${day.requests} 次调用）`}>
                  <span className="stats-day-val">{formatCompactTokens(day.totalTokens)}</span>
                  <div className="stats-day-track">
                    <div className="stats-day-bar" style={{ height: `${heightPct}%` }}>
                      <span className="completion" style={{ height: `${100 - promptPct}%` }} />
                      <span className="prompt" style={{ height: `${promptPct}%` }} />
                    </div>
                  </div>
                  <span className="stats-day-label">{shortDate}</span>
                </div>
              })}
            </div>
          </section>
        )}

        {summary.estimatedRequests > 0 && (
          <p className="hint">注：其中 {summary.estimatedRequests} 次调用的模型接口未返回精确用量，已按文本长度估算。</p>
        )}
      </>
    )}
  </div>
}
