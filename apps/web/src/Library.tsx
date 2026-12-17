import { useEffect, useState, type FormEvent } from 'react'
import { BookOpen, Brain, Pencil, Plus, Search, Trash2 } from 'lucide-react'
import { errorText, type Citation, type Memory } from './api'
import { Citations, ErrorNote } from './Shared'
import type { PageProps } from './Workspace'

export function Knowledge({ api, session }: PageProps) {
  const [query, setQuery] = useState('')
  const [root, setRoot] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [results, setResults] = useState<Citation[]>()
  async function search(e: FormEvent) {
    e.preventDefault()
    const params = new URLSearchParams({ q: query.trim() })
    if (root) params.set('root', root)
    setError('')
    setBusy(true)
    setResults(undefined)
    try {
      const data = await api<{ citations: Citation[] }>(`search?${params}`)
      setResults(data.citations ?? [])
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  if (!session.device.permissions.includes('read') || !session.roots.length) {
    return <p className="hint">请在 Mac 上授予此设备读取权限，并添加要检索的目录。</p>
  }
  return <div className="stack">
    <form onSubmit={search} className="stack">
      <select value={root} aria-label="检索目录" disabled={busy}
        onChange={e => { setRoot(e.target.value); setResults(undefined) }}>
        <option value="">全部授权目录</option>
        {session.roots.map(r => <option key={r.id} value={r.id}>{r.name}</option>)}
      </select>
      <div className="row">
        <input value={query} type="search" placeholder="输入关键词" aria-label="知识库关键词"
          disabled={busy} onChange={e => { setQuery(e.target.value); setResults(undefined) }} />
        <button className="primary" disabled={!query.trim() || busy}><Search />搜索</button>
      </div>
    </form>
    <ErrorNote message={error} />
    {results?.length ? <Citations items={results} session={session} />
      : <p className="hint"><BookOpen />{busy ? '正在检索…' : results ? '未找到相关段落。' : '搜索 Mac 已索引的文本和 Markdown 文档。'}</p>}
  </div>
}

export function Memories({ api, session }: PageProps) {
  const allowed = session.device.permissions.includes('memory')
  const [items, setItems] = useState<Memory[]>([])
  const [draft, setDraft] = useState<Memory>()
  const [removing, setRemoving] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  useEffect(() => {
    if (!allowed) return
    let closed = false
    api<{ memories: Memory[] }>('memories')
      .then(data => { if (!closed) setItems(data.memories ?? []) })
      .catch(e => { if (!closed) setError(errorText(e)) })
      .finally(() => { if (!closed) setBusy(false) })
    return () => { closed = true }
  }, [allowed, api])

  async function save(e: FormEvent) {
    e.preventDefault()
    if (!draft?.text.trim()) return
    setBusy(true)
    setError('')
    try {
      const path = draft.id ? `memories/${encodeURIComponent(draft.id)}` : 'memories'
      const saved = await api<Memory>(path, draft.id ? 'PUT' : 'POST', { text: draft.text.trim() })
      setItems(draft.id ? items.map(m => m.id === draft.id ? saved : m) : [saved, ...items])
      setDraft(undefined)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  async function remove() {
    setBusy(true)
    setError('')
    try {
      await api(`memories/${encodeURIComponent(removing)}`, 'DELETE')
      setItems(items.filter(m => m.id !== removing))
      setRemoving('')
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  if (!allowed) return <p className="hint">此设备没有记忆权限，请在 Mac 上授权。</p>
  return <div className="stack">
    <p className="hint">记忆保存在 Mac 上，仅在任务范围中勾选「使用记忆」后提供给模型。删除不会移除历史回答中的内容。</p>
    {draft ? <form onSubmit={save} className="stack">
      <textarea rows={4} autoFocus aria-label="记忆内容" placeholder="记录你的偏好或常用信息…"
        value={draft.text} onChange={e => setDraft({ ...draft, text: e.target.value })} />
      <div className="row">
        <button type="button" className="secondary" disabled={busy} onClick={() => setDraft(undefined)}>取消</button>
        <button className="primary" disabled={busy || !draft.text.trim()}>保存记忆</button>
      </div>
    </form> : <button className="secondary" disabled={busy || !!removing} onClick={() => setDraft({ id: '', text: '' })}>
      <Plus />添加记忆
    </button>}
    <ErrorNote message={error} />
    {!items.length && !busy && !draft && !error && <p className="hint"><Brain />还没有保存的记忆</p>}
    {items.map(m => <article className="memory" key={m.id}>
      <p>{m.text}</p>
      {removing === m.id ? <div className="row">
        <button className="secondary" disabled={busy} onClick={() => setRemoving('')}>取消</button>
        <button className="danger" disabled={busy} onClick={remove}>确认删除</button>
      </div> : <div className="row">
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => setDraft(m)}><Pencil />编辑</button>
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => setRemoving(m.id)}><Trash2 />删除</button>
      </div>}
    </article>)}
  </div>
}
