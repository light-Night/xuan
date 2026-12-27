import { useMemo, useState } from 'react'
import {
  FolderOpen, LoaderCircle, MessageSquare, Search, Trash2,
} from 'lucide-react'
import {
  errorText, formatCompactTokens, formatTime, statuses, taskPath,
  type Client, type Session, type Task,
} from './api'
import { ErrorNote } from './Shared'
import type { Thread } from './threads'

type ScopeFilter = 'all' | 'project' | 'ordinary'

type Props = {
  api: Client
  session: Session
  threads: Thread[]
  currentThreadId?: string
  open: (task?: Task) => void
  onDeleted: (ids: string[]) => void
  close: () => void
}

export function ConversationManager({ api, session, threads, currentThreadId, open, onDeleted, close }: Props) {
  const [filter, setFilter] = useState<ScopeFilter>('all')
  const [projectId, setProjectId] = useState('')
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState<Set<string>>(() => new Set())
  const [confirmBatch, setConfirmBatch] = useState(false)
  const [confirmOne, setConfirmOne] = useState<Thread | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const projects = useMemo(() => {
    const map = new Map<string, string>()
    for (const t of threads) {
      if (t.project) map.set(t.project.id, t.project.name)
    }
    return Array.from(map, ([id, name]) => ({ id, name }))
  }, [threads])

  const counts = useMemo(() => {
    let project = 0
    let ordinary = 0
    for (const t of threads) {
      if (t.project) project++
      else ordinary++
    }
    return { all: threads.length, project, ordinary }
  }, [threads])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return threads.filter(t => {
      if (filter === 'project' && !t.project) return false
      if (filter === 'ordinary' && t.project) return false
      if (filter === 'project' && projectId && t.project?.id !== projectId) return false
      if (!q) return true
      return t.title.toLowerCase().includes(q)
        || (t.project?.name.toLowerCase().includes(q) ?? false)
        || t.turns.some(turn => turn.prompt.toLowerCase().includes(q))
    })
  }, [threads, filter, projectId, query])

  const selectable = useMemo(() => filtered.filter(t => !t.active), [filtered])
  const selectedInView = useMemo(
    () => selectable.filter(t => selected.has(t.id)),
    [selectable, selected],
  )
  const allSelected = selectable.length > 0 && selectedInView.length === selectable.length

  function toggleOne(id: string) {
    setSelected(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
    setConfirmBatch(false)
  }

  function toggleAll() {
    setSelected(prev => {
      const next = new Set(prev)
      if (allSelected) {
        for (const t of selectable) next.delete(t.id)
      } else {
        for (const t of selectable) next.add(t.id)
      }
      return next
    })
    setConfirmBatch(false)
  }

  async function deleteSingle(thread: Thread) {
    setBusy(true)
    setError('')
    try {
      const res = await api<{ deleted: string[] }>(`${taskPath(thread.latest.id)}?thread=1`, 'DELETE')
      const ids = res.deleted ?? thread.turns.map(t => t.id)
      onDeleted(ids)
      setSelected(prev => {
        const next = new Set(prev)
        next.delete(thread.id)
        return next
      })
      setConfirmOne(null)
      if (currentThreadId === thread.id) open()
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  async function deleteSelected() {
    const targets = threads.filter(t => selected.has(t.id) && !t.active)
    if (!targets.length) return
    setBusy(true)
    setError('')
    try {
      const res = await api<{ deleted: string[] }>('tasks/delete', 'POST', {
        ids: targets.map(t => t.latest.id),
        thread: true,
      })
      const ids = res.deleted ?? targets.flatMap(t => t.turns.map(turn => turn.id))
      onDeleted(ids)
      const deletingCurrent = targets.some(t => t.id === currentThreadId)
      setSelected(new Set())
      setConfirmBatch(false)
      if (deletingCurrent) open()
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  const totalSelectedCount = useMemo(
    () => threads.filter(t => selected.has(t.id) && !t.active).length,
    [threads, selected],
  )

  return <div className="manage-threads stack">
    <div className="manage-filters">
      <div className="filter-pills" role="tablist" aria-label="筛选对话类型">
        <button type="button" role="tab" aria-selected={filter === 'all'}
          onClick={() => { setFilter('all'); setProjectId('') }}>全部 ({counts.all})</button>
        <button type="button" role="tab" aria-selected={filter === 'project'}
          onClick={() => setFilter('project')}>项目对话 ({counts.project})</button>
        <button type="button" role="tab" aria-selected={filter === 'ordinary'}
          onClick={() => { setFilter('ordinary'); setProjectId('') }}>普通对话 ({counts.ordinary})</button>
      </div>
      <div className="manage-search-row">
        <div className="field manage-search">
          <Search />
          <input aria-label="搜索对话" placeholder="搜索对话内容或项目…" value={query}
            onChange={e => setQuery(e.target.value)} />
        </div>
        {filter === 'project' && projects.length > 0 && (
          <select aria-label="按项目筛选" className="manage-project-select" value={projectId}
            onChange={e => setProjectId(e.target.value)}>
            <option value="">全部项目</option>
            {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>
        )}
      </div>
    </div>

    <div className="manage-bar row apart">
      <label className="manage-select-all">
        <input type="checkbox" checked={allSelected} disabled={!selectable.length || busy}
          onChange={toggleAll} />
        <span>全选当前列表{selectable.length ? `（${selectable.length}）` : ''}</span>
      </label>
      {totalSelectedCount > 0 && !confirmBatch && (
        <button type="button" className="danger manage-batch-btn" data-testid="batch-delete" disabled={busy}
          onClick={() => setConfirmBatch(true)}>
          <Trash2 />删除所选（{totalSelectedCount}）
        </button>
      )}
    </div>

    {confirmBatch && <div className="manage-confirm" role="alertdialog" aria-label="确认批量删除">
      <span>确定删除选中的 {totalSelectedCount} 条对话？删除后无法恢复。</span>
      <div className="row">
        <button type="button" className="secondary" disabled={busy} onClick={() => setConfirmBatch(false)}>取消</button>
        <button type="button" className="danger" data-testid="confirm-batch-delete" disabled={busy} onClick={deleteSelected}>
          {busy && <LoaderCircle className="spin" />}确认删除
        </button>
      </div>
    </div>}

    <ErrorNote message={error} />

    {!filtered.length ? (
      <p className="hint manage-empty">{threads.length ? '没有符合条件的对话。' : '暂无历史对话。'}</p>
    ) : (
      <div className="manage-list">
        {filtered.map(thread => {
          const model = session.models.find(m => m.id === thread.latest.model)
          const isConfirming = confirmOne?.id === thread.id
          return <article key={thread.id} className={selected.has(thread.id) ? 'selected' : ''}>
            <input type="checkbox" aria-label={`选择对话：${thread.title}`}
              checked={selected.has(thread.id)} disabled={thread.active || busy}
              onChange={() => toggleOne(thread.id)} />
            <button type="button" className="manage-item-main" onClick={() => { open(thread.latest); close() }}>
              <span className="manage-item-title truncate">
                {thread.project ? <FolderOpen /> : <MessageSquare />}
                <span className="truncate">{thread.title}</span>
              </span>
              <span className="manage-item-meta">
                {thread.project && <span className="manage-tag">{thread.project.name}</span>}
                <span>{thread.turns.length} 轮</span>
                <span>{model?.name || model?.model || thread.latest.model}</span>
                {thread.totalTokens > 0 && <span>{formatCompactTokens(thread.totalTokens)} tokens</span>}
                {thread.latest.status !== 'completed' && (
                  <span className={`manage-status ${thread.latest.status}`}>{statuses[thread.latest.status]}</span>
                )}
                {thread.updatedAt && <span>{formatTime(thread.updatedAt)}</span>}
              </span>
            </button>
            {isConfirming ? <div className="row manage-row-confirm">
              <button type="button" className="secondary" disabled={busy} onClick={() => setConfirmOne(null)}>取消</button>
              <button type="button" className="danger" data-testid={`confirm-delete-${thread.id}`} disabled={busy}
                onClick={() => deleteSingle(thread)}>确认</button>
            </div> : (
              <button type="button" className="icon manage-row-del"
                aria-label={`删除对话：${thread.title}`}
                title={thread.active ? '执行中无法删除' : '删除对话'}
                disabled={thread.active || busy}
                onClick={() => { setConfirmBatch(false); setConfirmOne(thread) }}>
                <Trash2 />
              </button>
            )}
          </article>
        })}
      </div>
    )}
    <p className="hint">正在执行或等待审批的对话需先停止后才能删除。删除对话不会清除历史 Token 统计。</p>
  </div>
}
