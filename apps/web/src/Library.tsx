import { useEffect, useState, type FormEvent } from 'react'
import { BookOpen, Brain, Check, Pencil, Plus, RefreshCw, Search, Sparkles, Trash2, X } from 'lucide-react'
import { errorText, type Citation, type Memory, type MemoryCandidate, type Skill } from './api'
import { Citations, ErrorNote } from './Shared'
import type { PageProps } from './Workspace'

export function Knowledge({ api, session }: PageProps) {
  const [query, setQuery] = useState('')
  const [root, setRoot] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [indexing, setIndexing] = useState(false)
  const [results, setResults] = useState<Citation[]>()
  async function reindex() {
    setError('')
    setIndexing(true)
    try {
      await api('search/reindex', 'POST', {})
    } catch (e) {
      setError(errorText(e))
    } finally {
      setIndexing(false)
    }
  }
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
      <div className="row">
        <select value={root} aria-label="检索目录" disabled={busy || indexing}
          onChange={e => { setRoot(e.target.value); setResults(undefined) }}>
          <option value="">全部授权目录</option>
          {session.roots.map(r => <option key={r.id} value={r.id}>{r.name}</option>)}
        </select>
        <button type="button" className="secondary" disabled={busy || indexing} onClick={reindex}>
          <RefreshCw className={indexing ? 'spin' : undefined} />{indexing ? '索引中…' : '重新索引'}
        </button>
      </div>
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
  const [candidates, setCandidates] = useState<MemoryCandidate[]>([])
  const [draft, setDraft] = useState<Memory>()
  const [removing, setRemoving] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  useEffect(() => {
    if (!allowed) return
    let closed = false
    Promise.all([
      api<{ memories: Memory[] }>('memories'),
      api<{ candidates: MemoryCandidate[] }>('memory-candidates'),
    ])
      .then(([memories, pending]) => {
        if (closed) return
        setItems(memories.memories ?? [])
        setCandidates(pending.candidates ?? [])
      })
      .catch(e => { if (!closed) setError(errorText(e)) })
      .finally(() => { if (!closed) setBusy(false) })
    return () => { closed = true }
  }, [allowed, api])

  async function resolveCandidate(id: string, confirm: boolean) {
    setBusy(true)
    setError('')
    try {
      if (confirm) {
        const saved = await api<Memory>(`memory-candidates/${encodeURIComponent(id)}`, 'POST', { confirm: true })
        setItems([saved, ...items])
      } else {
        await api(`memory-candidates/${encodeURIComponent(id)}`, 'POST', { confirm: false })
      }
      setCandidates(candidates.filter(c => c.id !== id))
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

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
    {!!candidates.length && <section className="stack">
      <p className="hint"><Sparkles />是否记住这些？来自最近的任务，只有你确认后才会长期生效。</p>
      {candidates.map(c => <article className="memory" key={c.id}>
        <p>{c.text}</p>
        <div className="row">
          <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => resolveCandidate(c.id, true)}><Check />记住</button>
          <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => resolveCandidate(c.id, false)}><X />忽略</button>
        </div>
      </article>)}
    </section>}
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

type SkillDraft = {
  id: string
  name: string
  description: string
  keywords: string
  instructions: string
  scaffold: string
}

function toDraft(skill: Skill): SkillDraft {
  return {
    id: skill.id, name: skill.name, description: skill.description,
    keywords: skill.keywords.join('、'), instructions: skill.instructions, scaffold: skill.scaffold ?? '',
  }
}

export function Skills({ api, session }: PageProps) {
  const allowed = session.device.permissions.includes('chat')
  const [items, setItems] = useState<Skill[]>([])
  const [draft, setDraft] = useState<SkillDraft>()
  const [removing, setRemoving] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)
  useEffect(() => {
    if (!allowed) return
    let closed = false
    api<{ skills: Skill[] }>('skills')
      .then(data => { if (!closed) setItems(data.skills ?? []) })
      .catch(e => { if (!closed) setError(errorText(e)) })
      .finally(() => { if (!closed) setBusy(false) })
    return () => { closed = true }
  }, [allowed, api])

  async function save(e: FormEvent) {
    e.preventDefault()
    if (!draft || !draft.name.trim() || !draft.instructions.trim()) return
    setBusy(true)
    setError('')
    try {
      const path = draft.id ? `skills/${encodeURIComponent(draft.id)}` : 'skills'
      const saved = await api<Skill>(path, draft.id ? 'PUT' : 'POST', {
        name: draft.name.trim(), description: draft.description.trim(),
        keywords: draft.keywords.split(/[、,，\s]+/).filter(Boolean),
        instructions: draft.instructions.trim(), scaffold: draft.scaffold.trim(),
      })
      setItems(draft.id ? items.map(s => s.id === draft.id ? saved : s) : [...items, saved])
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
      await api(`skills/${encodeURIComponent(removing)}`, 'DELETE')
      setItems(items.filter(s => s.id !== removing))
      setRemoving('')
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  if (!allowed) return <p className="hint">此设备没有对话权限，请在 Mac 上授权。</p>
  return <div className="stack">
    <p className="hint">输入框输入 / 可快速调用技能；未选择时会根据内容自动匹配。技能只指导回答风格，不会改变任务权限。</p>
    {draft ? <form onSubmit={save} className="stack project-form">
      <label>技能名称
        <input value={draft.name} maxLength={40} required disabled={busy} placeholder="例如：竞品分析"
          onChange={e => setDraft({ ...draft, name: e.target.value })} />
      </label>
      <label>一句话描述
        <input value={draft.description} maxLength={200} disabled={busy} placeholder="在技能列表中的说明"
          onChange={e => setDraft({ ...draft, description: e.target.value })} />
      </label>
      <label>触发关键词（用逗号或顿号分隔）
        <input value={draft.keywords} disabled={busy} placeholder="自动匹配时使用，例如：竞品、对比、分析"
          onChange={e => setDraft({ ...draft, keywords: e.target.value })} />
      </label>
      <label>指令
        <textarea rows={4} required disabled={busy} value={draft.instructions}
          placeholder="告诉模型应如何组织输出"
          onChange={e => setDraft({ ...draft, instructions: e.target.value })} />
      </label>
      <label>引导模板（可选）
        <textarea rows={2} disabled={busy} value={draft.scaffold}
          placeholder="选择技能后填入输入框的起始文本"
          onChange={e => setDraft({ ...draft, scaffold: e.target.value })} />
      </label>
      <div className="row">
        <button type="button" className="secondary" disabled={busy} onClick={() => setDraft(undefined)}>取消</button>
        <button className="primary" disabled={busy || !draft.name.trim() || !draft.instructions.trim()}>保存技能</button>
      </div>
    </form> : <button className="secondary" disabled={busy || !!removing} onClick={() => setDraft(toDraft({
      id: '', name: '', description: '', keywords: [], instructions: '', scaffold: '', builtin: false,
    }))}><Plus />新建技能</button>}
    <ErrorNote message={error} />
    {!items.length && !busy && !draft && !error && <p className="hint"><Sparkles />暂无技能</p>}
    {items.map(s => <article className="memory" key={s.id}>
      <p><strong>{s.name}</strong>{s.builtin ? '（内置）' : ''}</p>
      {s.description && <p>{s.description}</p>}
      {!!s.keywords.length && <p className="hint">关键词：{s.keywords.join('、')}</p>}
      {!s.builtin && (removing === s.id ? <div className="row">
        <button className="secondary" disabled={busy} onClick={() => setRemoving('')}>取消</button>
        <button className="danger" disabled={busy} onClick={remove}>确认删除</button>
      </div> : <div className="row">
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => setDraft(toDraft(s))}><Pencil />编辑</button>
        <button className="text-btn" disabled={busy || !!draft || !!removing} onClick={() => setRemoving(s.id)}><Trash2 />删除</button>
      </div>)}
    </article>)}
  </div>
}
