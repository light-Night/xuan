import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import {
  ArrowUp, ChevronDown, FilePenLine, Folder, History, Lightbulb, ListChecks, LoaderCircle,
  LockKeyhole, MessageSquare, Orbit, Paperclip, ShieldCheck, SlidersHorizontal, Sparkles, X, Zap,
} from 'lucide-react'
import { errorText, grants, projectPath, type Attachment, type Project, type Skill, type Task } from './api'
import { Projects } from './Projects'
import { ErrorNote, Modal } from './Shared'
import { getProjectNewChatState, type Thread } from './threads'
import type { PageProps } from './Workspace'

const examples = [
  { title: '整理笔记', icon: FilePenLine, text: '帮我把以下笔记整理成要点，并列出待办事项：\n' },
  { title: '制定计划', icon: ListChecks, text: '请为我制定一份循序渐进的学习计划，目标是：' },
  { title: '激发灵感', icon: Lightbulb, text: '请从不同角度为我提供五个创意，主题是：' },
]
const external = ['network', 'command', 'mcp', 'cloud']
const externalTools = ['network', 'command', 'mcp']
// Plain text only for now; the same limits are enforced again by the daemon.
const maxAttachments = 8
const maxAttachmentBytes = 64 << 10
const maxAttachmentsBytes = 128 << 10

const bytes = (text: string) => new Blob([text]).size

function toggle(list: string[], value: string) {
  return list.includes(value) ? list.filter(v => v !== value) : [...list, value]
}

function projectDefaultPermissions(session: PageProps['session'], project: Project, localOnly: boolean) {
  const can = (name: string) => session.device.permissions.includes(name)
  const list = ['read']
  const root = session.roots.find(r => r.id === project.root)
  if (can('write') && root?.writable) list.push('write')
  if (!localOnly) {
    for (const p of externalTools) {
      if (can(p)) list.push(p)
    }
  }
  return list
}

type Props = PageProps & {
  ready: boolean
  created: (task: Task) => void
  parent?: Task
  initialProject?: Project
  initialCarry?: Task
  initialPrompt?: string
  initialAttachments?: Attachment[]
  threads?: Thread[]
  open?: (task?: Task) => void
}

export function Composer({ api, session, parent, initialProject, initialCarry, initialPrompt, initialAttachments, threads, open, ready, created }: Props) {
  const textarea = useRef<HTMLTextAreaElement>(null)
  const picker = useRef<HTMLInputElement>(null)
  const can = (name: string) => session.device.permissions.includes(name)
  const [carry, setCarry] = useState(initialCarry)
  // Both a follow-up and a carried conversation keep the grants of their source.
  const base = parent ?? carry
  const [prompt, setPrompt] = useState(initialPrompt ?? '')
  const [attachments, setAttachments] = useState<Attachment[]>(initialAttachments ?? [])
  const [dropping, setDropping] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [showScope, setShowScope] = useState(false)
  const [localOnly, setLocal] = useState(base?.localOnly ?? true)
  const [permissions, setPermissions] = useState<string[]>(() =>
    base?.permissions ?? (initialProject ? projectDefaultPermissions(session, initialProject, true) : []),
  )
  const [roots, setRoots] = useState<string[]>(base?.roots ?? (initialProject ? [initialProject.root] : []))
  const [project, setProject] = useState(base?.project ?? initialProject)
  const [useMemory, setMemory] = useState(() => base?.useMemory ?? (Boolean(initialProject) && can('memory')))
  const [fast, setFast] = useState(() => Boolean(base?.fast))
  const [selected, setSelected] = useState(base?.model ?? '')
  const [skill, setSkill] = useState<Skill>()
  const [skills, setSkills] = useState<Skill[]>([])
  const [slashIndex, setSlashIndex] = useState(0)
  useEffect(() => {
    let closed = false
    void (async () => {
      try {
        const data = await api<{ skills: Skill[] }>('skills')
        if (!closed) setSkills(data.skills ?? [])
      } catch { /* 技能列表加载失败不阻塞输入 */ }
    })()
    return () => { closed = true }
  }, [api])
  useEffect(() => {
    if (!initialPrompt) return
    const el = textarea.current
    el?.focus()
    el?.setSelectionRange(el.value.length, el.value.length)
  }, [initialPrompt])
  const fixed = (name: string) => base?.permissions?.includes(name) || (!!project && name === 'read')
  const models = session.models.filter(m => m.local || can('cloud'))
  const available = models.filter(m => !localOnly || m.local)
  const model = available.find(m => m.id === selected) ?? available[0]
  const files = permissions.includes('read') || permissions.includes('write')
  const activeRoots = files ? roots.filter(id => session.roots.some(r => r.id === id)) : []
  const count = permissions.length + Number(useMemory)
  const projectThreads = !parent && project && threads
    ? threads.filter(t => t.project?.id === project.id)
    : []
  const projectChatState = !base && project && threads
    ? getProjectNewChatState(projectThreads, session)
    : undefined
  const blockedByExisting = Boolean(projectChatState && !projectChatState.allowed)
  const rootIssue = project && !activeRoots.length
    ? '项目文件夹不可用，请在 Mac 上检查授权或新建会话。'
    : files && !activeRoots.length
    ? (session.roots.length ? '请选择至少一个目录。' : '请先在 Mac 上授权目录。')
    : permissions.includes('write') && !session.roots.some(r => activeRoots.includes(r.id) && r.writable !== false)
      ? '请选择至少一个可写目录。' : ''
  const slashRaw = prompt.startsWith('/') && !/\s/.test(prompt.slice(1)) ? prompt.slice(1).toLowerCase() : null
  const matches = useMemo(() => slashRaw === null ? [] : skills.filter(s =>
    !slashRaw || s.name.toLowerCase().includes(slashRaw) || s.id.toLowerCase().includes(slashRaw) ||
    s.description.toLowerCase().includes(slashRaw) || s.keywords.some(k => k.toLowerCase().includes(slashRaw))),
    [skills, slashRaw])
  const slashOpen = slashRaw !== null && matches.length > 0
  useEffect(() => { setSlashIndex(0) }, [slashRaw])

  // The browser reads the file the user picked; the text travels with the task
  // instead of granting the daemon access to a path outside the chosen roots.
  async function addFiles(picked: FileList | null) {
    if (!picked?.length) return
    setError('')
    const next = [...attachments]
    let total = next.reduce((n, a) => n + bytes(a.text), 0)
    for (const file of Array.from(picked)) {
      if (next.length >= maxAttachments) {
        setError(`附件最多 ${maxAttachments} 个。`)
        break
      }
      if (file.size > maxAttachmentBytes) {
        setError(`「${file.name}」超过 64KB，已跳过。`)
        continue
      }
      let text: string
      try {
        text = await file.text()
      } catch {
        setError(`无法读取「${file.name}」。`)
        continue
      }
      if (text.includes('\u0000')) {
        setError(`「${file.name}」不是文本文件，一期只支持文本类附件。`)
        continue
      }
      if (!text.trim()) {
        setError(`「${file.name}」是空文件。`)
        continue
      }
      const size = bytes(text)
      if (total + size > maxAttachmentsBytes) {
        setError('附件合计不能超过 128KB，已跳过。')
        continue
      }
      total += size
      next.push({ name: file.name, text })
    }
    setAttachments(next)
  }

  function chooseSkill(next: Skill) {
    setSkill(next)
    setPrompt('')
    textarea.current?.focus()
  }

  function chooseProject(next?: Project) {
    setCarry(undefined)
    setProject(next)
    setRoots(next ? [next.root] : [])
    if (next) {
      setPermissions(projectDefaultPermissions(session, next, localOnly))
      setMemory(can('memory'))
    } else {
      setPermissions(permissions.filter(p => p !== 'read' && p !== 'write'))
      setMemory(false)
    }
    setError('')
  }

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!prompt.trim() || !ready || busy || !model || blockedByExisting) return
    if (rootIssue) { setShowScope(true); return }
    setBusy(true)
    setError('')
    try {
      const task = await api<Task>('tasks', 'POST', {
        prompt: prompt.trim(), parentId: parent?.id || '', model: model.id, localOnly,
        permissions, roots: activeRoots, useMemory, autoRun: true,
        ...(attachments.length > 0 && { attachments }),
        ...(fast && { fast: true }),
        ...(carry && { carryFrom: carry.id }),
        ...(skill && { skillId: skill.id }),
        ...(project && { projectId: project.id }),
      })
      setPrompt('')
      setAttachments([])
      setSkill(undefined)
      created(task)
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  function toggleLocal() {
    if (!localOnly) {
      setPermissions(permissions.filter(p => !external.includes(p)))
      setSelected('')
    } else if (project) {
      const extra = externalTools.filter(p => can(p) && !permissions.includes(p))
      if (extra.length) setPermissions([...permissions, ...extra])
    }
    setLocal(!localOnly)
  }

  return <div className={parent ? 'continue' : 'welcome'}>
    <div className="writer">
      {!parent && <div className="greeting">
        <img width="58" height="58" alt="" src="/xuan.svg" />
        <h1>今天想做些什么？</h1>
        <p>告诉我你的目标，Xuan 会自动规划并执行。</p>
      </div>}
      {!parent && <Projects api={api} session={session} project={project} choose={chooseProject} disabled={busy || !ready} />}
      {blockedByExisting && projectChatState?.activeThread && <div className="project-notice" data-testid="project-continue-notice">
        <span><MessageSquare />该项目已有可用对话「{projectChatState.activeThread.title}」且上下文充足，请继续原对话；上下文不足时可新建。</span>
        {open && <button type="button" className="primary" onClick={() => open(projectChatState.activeThread!.latest)}>继续原对话</button>}
      </div>}
      <form className={`composer${dropping ? ' dropping' : ''}`} onSubmit={submit}
        onDragOver={e => { e.preventDefault(); setDropping(true) }}
        onDragLeave={() => setDropping(false)}
        onDrop={e => { e.preventDefault(); setDropping(false); void addFiles(e.dataTransfer?.files ?? null) }}>
        <input ref={picker} type="file" multiple className="attachment-input" data-testid="attachment-input"
          aria-label="添加附件"
          onChange={e => { void addFiles(e.target.files); e.currentTarget.value = '' }} />
        {slashOpen && <div className="slash-menu" role="listbox" aria-label="技能" data-testid="skill-menu">
          {matches.map((s, i) => <button type="button" key={s.id} role="option" aria-selected={i === slashIndex}
            className={`slash-item${i === slashIndex ? ' active' : ''}`}
            onMouseEnter={() => setSlashIndex(i)}
            onClick={() => chooseSkill(s)}>
            <Sparkles />
            <span className="slash-name truncate">{s.name}</span>
            {s.builtin && <em>内置</em>}
            <span className="slash-desc truncate">{s.description}</span>
          </button>)}
        </div>}
        <textarea name="prompt" aria-label="任务描述" data-testid="prompt"
          ref={textarea} rows={parent ? 1 : 3} value={prompt} disabled={busy || blockedByExisting}
          placeholder={blockedByExisting ? '请点击上方「继续原对话」，或切回普通会话…' : parent ? '继续追问…' : '输入你的问题或任务…（输入 / 选择技能）'} onChange={e => setPrompt(e.target.value)}
          onKeyDown={e => {
            if (slashOpen && !e.nativeEvent.isComposing) {
              if (e.key === 'ArrowDown') { e.preventDefault(); setSlashIndex(i => (i + 1) % matches.length); return }
              if (e.key === 'ArrowUp') { e.preventDefault(); setSlashIndex(i => (i - 1 + matches.length) % matches.length); return }
              if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); chooseSkill(matches[Math.min(slashIndex, matches.length - 1)]); return }
              if (e.key === 'Escape') { e.preventDefault(); setPrompt(''); return }
            }
            if (e.key === 'Enter' && !e.nativeEvent.isComposing && !e.shiftKey &&
              (e.ctrlKey || e.metaKey || !matchMedia('(pointer: coarse)').matches)) {
              e.preventDefault()
              e.currentTarget.form?.requestSubmit()
            }
          }} />
        {attachments.length > 0 && <div className="attachments" data-testid="attachments">
          {attachments.map((a, i) => <span className="skill-chip" key={`${a.name}-${i}`} data-testid="attachment-chip" title={a.name}>
            <Paperclip /><span className="truncate">{a.name}</span>
            <button type="button" aria-label={`移除附件 ${a.name}`}
              onClick={() => setAttachments(attachments.filter((_, j) => j !== i))}><X /></button>
          </span>)}
        </div>}
        {carry && <div className="skill-chip" data-testid="carry-chip" title="发送后会先整理上一段对话的要点，再回答问题">
          <History /><span className="truncate">带入上一段对话的要点：{carry.prompt}</span>
          <button type="button" aria-label="不带入上一段对话" onClick={() => setCarry(undefined)}><X /></button>
        </div>}
        {skill && <div className="skill-chip" data-testid="skill-chip">
          <Sparkles /><span className="truncate">{skill.name}</span>
          <button type="button" aria-label="移除技能" onClick={() => setSkill(undefined)}><X /></button>
        </div>}
        <div className="toolbar">
          <label className="model">
            <Orbit /><span className="truncate">{model?.model || '无可用模型'}</span><ChevronDown />
            <select value={model?.id ?? ''} aria-label="选择模型" data-testid="model"
              onChange={e => {
                if (e.target.selectedOptions[0]?.dataset.settings) window.dispatchEvent(new Event('xuan:manage-models'))
                else setSelected(e.target.value)
              }}>
              {!model && <option value="">无可用模型</option>}
              {models.map(m => <option key={m.id} value={m.id} disabled={localOnly && !m.local}>
                {m.name} · {m.model} · {m.local ? '本地' : '云端'}
              </option>)}
              <option data-settings="true" value="__settings__">管理模型与 API…</option>
            </select>
          </label>
          <button type="button" className="tool" data-testid="scope" onClick={() => setShowScope(true)}>
            <SlidersHorizontal />任务范围{count > 0 && <b>{count}</b>}
          </button>
          <button type="button" className="tool" data-testid="attach" title="添加文本类附件，也可直接拖入输入框"
            disabled={busy || blockedByExisting} onClick={() => picker.current?.click()}>
            <Paperclip />附件{attachments.length > 0 && <b>{attachments.length}</b>}
          </button>
          <button type="button" className={`tool${fast ? ' active' : ''}`} data-testid="fast-mode"
            aria-pressed={fast} title="跳过自动检索，直接快速作答"
            onClick={() => setFast(v => !v)}>
            <Zap />快速
          </button>
          <span className="spacer" />
          <button type="button" aria-label={localOnly ? '仅本地模式' : '允许外部访问'} className="privacy"
            onClick={() => setShowScope(true)}>{localOnly ? <LockKeyhole /> : <ShieldCheck />}
            <span>{localOnly ? '仅本地' : '可外发'}</span></button>
          <button className="send" data-testid="create" title="发送" aria-label="发送"
            onMouseDown={e => e.preventDefault()}
            disabled={!ready || !model || !prompt.trim() || busy || blockedByExisting}>
            {busy ? <LoaderCircle className="spin" /> : <ArrowUp />}
          </button>
        </div>
      </form>
      {(!model || rootIssue) && <p className="hint">
        {rootIssue || '无可用模型，请检查任务范围或在「设置」中添加模型。'}
      </p>}
      {model && !model.local && <p className="hint">此任务将使用云端模型 {model.name}，请勿在问题中包含敏感信息。</p>}
      <ErrorNote message={error} />
      {!parent && <div className="examples">
        {examples.map(({ title, icon: Icon, text }) =>
          <button key={title} onClick={() => { setPrompt(text); textarea.current?.focus() }}><Icon />{title}</button>)}
      </div>}
      {!parent && <p className="hint slash-hint"><Sparkles />输入 / 可快速调用技能；未选择时会根据内容自动匹配。</p>}
    </div>
    {showScope && <Modal title="任务范围" close={() => setShowScope(false)}>
      <div className="stack">
        <label className="mode"><LockKeyhole />仅本地
          <input type="checkbox" className="switch" checked={localOnly} data-testid="local-only"
            onChange={toggleLocal} disabled={external.some(fixed)} />
        </label>
        <p className="hint">仅本地模式禁用云端模型、网络、命令和 MCP。关闭后可在输入框下方选择已授权的云端模型。</p>
        {base && <p className="hint">{parent ? '追问' : '带入要点的对话'}会沿用上文的必要权限。如需缩小范围，请新建会话。</p>}
        <h3>本次授权</h3>
        <div className="checks">
          {['read', 'write', 'network', 'command', 'mcp'].map(p =>
            <label key={p}>
              <input type="checkbox" data-testid={`permission-${p}`} checked={permissions.includes(p)}
                disabled={!can(p) || fixed(p) || (localOnly && external.includes(p)) ||
                  (p === 'write' && !!project && !session.roots.find(r => r.id === project.root)?.writable)}
                onChange={() => setPermissions(toggle(permissions, p))} />
              {grants[p]}
            </label>)}
          <label><input type="checkbox" data-testid="use-memory" checked={useMemory}
            disabled={!can('memory') || base?.useMemory} onChange={() => setMemory(!useMemory)} />使用记忆</label>
        </div>
        {files && <>
          <h3><Folder />{project ? '项目文件夹' : '选择目录'}</h3>
          {project ? <p className="hint">{project.name} · {projectPath(session, project)}（仅限此文件夹及其子目录）</p>
          : <div className="checks">
            {session.roots.map(r => <label key={r.id}>
              <input type="checkbox" data-testid={`root-${r.id}`} checked={activeRoots.includes(r.id)}
                onChange={() => setRoots(toggle(roots, r.id))} />{r.name}{r.writable === false && '（只读）'}
            </label>)}
          </div>}
          {rootIssue && <p className="hint">{rootIssue}</p>}
        </>}
        <p className="hint">{project
          ? '项目会话默认启用该项目文件夹的全部可用权限，可按需取消。敏感操作在执行前仍需单独审批。'
          : '未获设备授权的选项不可用。敏感操作在执行前需要单独审批。'}</p>
        <button className="primary" onClick={() => setShowScope(false)}>完成</button>
      </div>
    </Modal>}
  </div>
}
