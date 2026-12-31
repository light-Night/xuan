import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  BookOpen, Brain, ChevronDown, ChevronRight, ChevronUp, Clock, Ellipsis, FolderOpen, Folders,
  History, LoaderCircle, LogOut, Menu, MessageSquare, MonitorSmartphone, Moon, PanelLeft, Plus,
  Settings, ShieldCheck, SlidersHorizontal, Sparkles, Sun, Trash2, X,
} from 'lucide-react'
import {
  createClient, errorText, grants, statuses, taskPath,
  type Client, type Project, type Session, type Task,
} from './api'
import { useTasks } from './useTasks'
import { Brand, ErrorNote, Modal } from './Shared'
import { Knowledge, Memories, Skills } from './Library'
import { Schedules } from './Schedules'
import { Conversation } from './Conversation'
import { Composer } from './Composer'
import { ConversationManager } from './ConversationManager'
import { FolderManager } from './FolderManager'
import { ModelSettings } from './ModelSettings'
import { useTheme } from './theme'
import { buildThreads, getContextStatus, getProjectNewChatState, type Thread } from './threads'

type Panel = 'memory' | 'knowledge' | 'device' | 'settings' | 'manage' | 'skills' | 'schedules'
export type PageProps = { api: Client; session: Session }
const connections = { connecting: '连接中', online: 'Mac 已连接', retry: '正在重连' }

function Device({ api, session, done }: PageProps & { done: () => void }) {
  const [confirm, setConfirm] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function logout() {
    setBusy(true)
    try {
      await api('logout', 'POST')
      done()
    } catch (e) {
      setError(errorText(e))
      setBusy(false)
    }
  }
  return <div className="stack">
    <h3><MonitorSmartphone />{session.device.name}</h3>
    <div className="tags">{session.device.permissions.map(p => <span key={p}>{grants[p] || p}</span>)}</div>
    <p className="hint">权限在 Mac 上配对时授予。解除配对会停止此浏览器正在执行的任务。</p>
    {confirm ? <div className="row">
      <button className="secondary" disabled={busy} onClick={() => setConfirm(false)}>取消</button>
      <button className="danger" disabled={busy} onClick={logout}>确认解除配对</button>
    </div> : <button className="danger" onClick={() => setConfirm(true)}><LogOut />解除配对</button>}
    <ErrorNote message={error} />
  </div>
}

export function Workspace({ session, refresh, unpair }: {
  session: Session; refresh: (session: Session) => void; unpair: (reason?: string) => void
}) {
  const api = useMemo(() => createClient(session.csrf, unpair), [session.csrf, unpair])
  const { tasks, connection, addTask, removeTasks } = useTasks(api, refresh)
  const { theme, toggle: toggleTheme } = useTheme()
  const [savedProjects, setSavedProjects] = useState<Project[]>([])
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set())
  const [panel, setPanel] = useState<Panel>()
  const [sidebar, setSidebar] = useState(false)
  const [compact, setCompact] = useState(false)
  const [draft, setDraft] = useState(0)
  const [draftProject, setDraftProject] = useState<Project>()
  const [draftCarry, setDraftCarry] = useState<Task>()
  const [draftPrompt, setDraftPrompt] = useState<string>()
  const [deleteTarget, setDeleteTarget] = useState<Thread>()
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState('')
  const [hash, setHash] = useState(location.hash)
  const applied = useRef(location.hash)

  const threads = useMemo(() => buildThreads(tasks), [tasks])
  const current = tasks.find(t => hash === `#task=${encodeURIComponent(t.id)}`)
  const currentThread = useMemo(
    () => current ? threads.find(th => th.turns.some(t => t.id === current.id)) : undefined,
    [current, threads],
  )
  const ready = connection === 'online'
  const canRead = session.device.permissions.includes('read')
  const dismiss = useCallback(() => { setPanel(undefined); setSidebar(false) }, [])

  const loadProjects = useCallback(() => {
    if (!canRead) {
      setSavedProjects([])
      return
    }
    api<{ projects: Project[] }>('projects')
      .then(data => setSavedProjects(data.projects ?? []))
      .catch(() => {})
  }, [api, canRead])

  useEffect(() => {
    loadProjects()
  }, [loadProjects, session.roots])

  useEffect(() => {
    // The event for our own navigation arrives late; by then the user may have
    // opened another panel, which must stay open.
    const change = () => {
      if (location.hash === applied.current) return
      applied.current = location.hash
      setHash(location.hash)
      dismiss()
    }
    const settings = () => setPanel('settings')
    const projectsChanged = () => loadProjects()
    window.addEventListener('hashchange', change)
    window.addEventListener('xuan:manage-models', settings)
    window.addEventListener('xuan:projects-changed', projectsChanged)
    return () => {
      window.removeEventListener('hashchange', change)
      window.removeEventListener('xuan:manage-models', settings)
      window.removeEventListener('xuan:projects-changed', projectsChanged)
    }
  }, [dismiss, loadProjects])

  const projectGroups = useMemo(() => {
    const map = new Map<string, { project: Project; threads: Thread[] }>()
    for (const p of savedProjects) {
      map.set(p.id, { project: p, threads: [] })
    }
    for (const thread of threads) {
      if (!thread.project) continue
      const existing = map.get(thread.project.id)
      if (existing) existing.threads.push(thread)
      else map.set(thread.project.id, { project: thread.project, threads: [thread] })
    }
    return Array.from(map.values()).map(group => ({
      ...group,
      newChat: getProjectNewChatState(group.threads, session),
    }))
  }, [savedProjects, threads, session])

  const ordinaryThreads = useMemo(() => threads.filter(t => !t.project), [threads])

  function navigate(next: string) {
    location.hash = next
    applied.current = location.hash
    setHash(location.hash)
    dismiss()
  }

  function open(task?: Task) {
    navigate(task ? `task=${encodeURIComponent(task.id)}` : '')
    if (!task) {
      setDraftProject(undefined)
      setDraftCarry(undefined)
      setDraftPrompt(undefined)
      setDraft(n => n + 1)
    }
  }

  function startChat(project?: Project, carry?: Task, prompt?: string) {
    navigate('')
    setDraftProject(project)
    setDraftCarry(carry)
    setDraftPrompt(prompt)
    setDraft(n => n + 1)
  }

  function created(task: Task) {
    addTask(task)
    setDraftProject(undefined)
    setDraftCarry(undefined)
    setDraftPrompt(undefined)
    open(task)
  }

  function show(next: Panel) { setSidebar(false); setPanel(next) }

  function toggleProject(id: string) {
    setCollapsed(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  async function confirmSidebarDelete() {
    if (!deleteTarget || deleting) return
    setDeleting(true)
    setDeleteError('')
    try {
      const res = await api<{ deleted: string[] }>(`${taskPath(deleteTarget.latest.id)}?thread=1`, 'DELETE')
      removeTasks(res.deleted ?? deleteTarget.turns.map(t => t.id))
      const wasCurrent = currentThread?.id === deleteTarget.id
      setDeleteTarget(undefined)
      if (wasCurrent) open()
    } catch (e) {
      setDeleteError(errorText(e))
    } finally {
      setDeleting(false)
    }
  }

  function renderThreadItem(thread: Thread) {
    const isCurrent = currentThread?.id === thread.id
    return <div key={thread.id} className={`thread-row ${isCurrent ? 'current' : ''}`}>
      <button className="thread-btn" aria-current={isCurrent ? 'page' : undefined}
        title={thread.title} onClick={() => open(thread.latest)}>
        <MessageSquare />
        <span className="truncate">{thread.title}</span>
        {thread.turns.length > 1 && <span className="turn-count">{thread.turns.length}轮</span>}
        {thread.latest.status !== 'completed' &&
          <span className={`dot ${thread.latest.status}`} title={statuses[thread.latest.status]} aria-label={statuses[thread.latest.status]} />}
      </button>
      <button className="icon thread-del" aria-label={`删除对话：${thread.title}`}
        title={thread.active ? '请先停止执行中的任务再删除' : '删除对话'}
        disabled={thread.active}
        onClick={() => { setDeleteError(''); setDeleteTarget(thread) }}>
        <Trash2 />
      </button>
    </div>
  }

  const nav = <aside>
    <header><Brand />
      <button className="icon desktop" aria-label="收起侧栏" onClick={() => setCompact(true)}><PanelLeft /></button>
      <button className="icon mobile" aria-label="关闭侧栏" onClick={dismiss}><X /></button>
    </header>
    <button className="primary new" data-testid="new-chat" onClick={() => open()}><Plus />新会话</button>
    <nav>
      <button onClick={() => show('knowledge')}><BookOpen />知识库</button>
      <button onClick={() => show('memory')}><Brain />长期记忆</button>
      <button onClick={() => show('skills')} data-testid="open-skills"><Sparkles />技能</button>
      <button onClick={() => show('schedules')} data-testid="open-schedules"><Clock />定时任务</button>
    </nav>
    <div className="recent">
      {!!projectGroups.length && <section className="sidebar-section" aria-label="项目对话">
        <div className="section-head">
          <h3 className="history"><Folders />项目</h3>
          {!!threads.length && <button className="text-btn manage-trigger" data-testid="manage-chats"
            onClick={() => show('manage')}><SlidersHorizontal />管理</button>}
        </div>
        {projectGroups.map(({ project, threads: pThreads, newChat }) => {
          const isCollapsed = collapsed.has(project.id)
          return <div key={project.id} className="project-group" data-testid={`project-group-${project.id}`}>
            <div className="project-group-head">
              <button className="project-toggle" aria-expanded={!isCollapsed}
                onClick={() => {
                  if (!pThreads.length) startChat(project)
                  else toggleProject(project.id)
                }}>
                {isCollapsed ? <ChevronRight className="caret" /> : <ChevronDown className="caret" />}
                <FolderOpen />
                <span className="truncate">{project.name}</span>
                {pThreads.length > 0 && <small className="project-count">{pThreads.length}</small>}
              </button>
              <button className="icon project-new-btn"
                aria-label={`在项目「${project.name}」下发起新对话`}
                title={newChat.allowed ? `在项目「${project.name}」下发起新对话` : newChat.reason}
                disabled={!newChat.allowed}
                onClick={() => {
                  // Leaving a conversation that ran out of context takes its notes along.
                  const from = newChat.activeThread
                  const carry = from && !from.active && from.latest.status !== 'planned' &&
                    getContextStatus(from, session).level !== 'ok'
                  startChat(project, carry ? from.latest : undefined)
                }}>
                <Plus />
              </button>
            </div>
            {!isCollapsed && <div className="project-threads">
              {pThreads.length ? pThreads.map(renderThreadItem) : <p className="hint project-empty-hint">暂无对话</p>}
            </div>}
          </div>
        })}
      </section>}

      <section className="sidebar-section" aria-label="最近会话">
        <div className="section-head">
          <h3 className="history"><History />{projectGroups.length ? '普通会话' : '最近会话'}</h3>
          {!projectGroups.length && !!threads.length && (
            <button className="text-btn manage-trigger" data-testid="manage-chats"
              onClick={() => show('manage')}><SlidersHorizontal />管理</button>
          )}
        </div>
        {!ordinaryThreads.length && !projectGroups.length && <p className="hint">暂无会话</p>}
        {!ordinaryThreads.length && !!projectGroups.length && <p className="hint">暂无普通会话</p>}
        {ordinaryThreads.map(renderThreadItem)}
      </section>
    </div>
    <nav><button onClick={() => show('settings')}><Settings />设置</button></nav>
    <button className="device" onClick={() => show('device')}>
      <span className="avatar"><MonitorSmartphone /></span>
      <span className="truncate">{session.device.name}<small>设备与权限</small></span><ChevronUp />
    </button>
  </aside>

  return <div className={`workspace ${compact ? 'compact' : ''}`}>
    <div className="desktop">{!compact && !sidebar && nav}</div>
    {sidebar && <Modal title="导航" close={dismiss}>{nav}</Modal>}
    <FolderManager api={api} session={session} refresh={refresh}>
    <main>
      <header className="topbar">
        <button className="icon mobile" aria-label="打开侧栏" onClick={() => setSidebar(true)}><Menu /></button>
        {compact && <button className="icon desktop" aria-label="展开侧栏" onClick={() => setCompact(false)}><PanelLeft /></button>}
        <strong className="truncate">
          {currentThread ? currentThread.title : draftProject ? `${draftProject.name} · 新对话` : '新会话'}
        </strong>
        <span className={`connection ${connection}`} role="status"><span className="dot" />{connections[connection]}</span>
        <button className="icon" data-testid="toggle-theme" onClick={toggleTheme}
          aria-label={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}
          title={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}>
          {theme === 'dark' ? <Sun /> : <Moon />}
        </button>
        <button className="icon" aria-label="设备与权限" onClick={() => show('device')}>
          <ShieldCheck className="desktop" /><Ellipsis className="mobile" />
        </button>
      </header>
      {current && currentThread ? <Conversation key={currentThread.id} api={api} session={session} task={current}
        tasks={tasks} ready={ready} created={created} open={open}
        onDelete={removeTasks} onNewChat={startChat} />
        : hash.startsWith('#task=') ? <div className="center">{ready ? '找不到此会话' : '正在同步会话…'}
          <button className="secondary" onClick={() => open()}>新会话</button></div>
        : <Composer key={`${draft}-${draftProject?.id ?? ''}`} api={api} session={session} ready={ready}
          created={created} initialProject={draftProject} initialCarry={draftCarry} initialPrompt={draftPrompt} threads={threads} open={open} />}
    </main>
    </FolderManager>
    {panel && <Modal title={{ memory: '长期记忆', knowledge: '知识库', device: '设备与权限', settings: '设置', manage: '管理对话', skills: '技能', schedules: '定时任务' }[panel]} close={dismiss}>
      {panel === 'settings' && <ModelSettings session={session} api={api} refresh={refresh}
        device={() => show('device')} folders={() => {
          dismiss()
          window.dispatchEvent(new Event('xuan:manage-folders'))
        }} />}
      {panel === 'knowledge' && <Knowledge session={session} api={api} />}
      {panel === 'memory' && <Memories session={session} api={api} />}
      {panel === 'skills' && <Skills session={session} api={api} />}
      {panel === 'schedules' && <Schedules session={session} api={api} />}
      {panel === 'device' && <Device session={session} api={api} done={() => unpair('')} />}
      {panel === 'manage' && <ConversationManager api={api} session={session} threads={threads}
        currentThreadId={currentThread?.id} open={open} onDeleted={removeTasks} close={dismiss} />}
    </Modal>}
    {deleteTarget && <Modal title="删除对话" close={() => !deleting && setDeleteTarget(undefined)}>
      <div className="stack">
        <p>确定要删除对话「{deleteTarget.title}」吗？{deleteTarget.turns.length > 1 ? `将一并删除该对话中的全部 ${deleteTarget.turns.length} 轮记录。` : ''}</p>
        <p className="hint">删除后无法恢复。历史 Token 统计数据仍会保留。</p>
        <ErrorNote message={deleteError} />
        <div className="row apart">
          <button className="secondary" disabled={deleting} onClick={() => setDeleteTarget(undefined)}>取消</button>
          <button className="danger" data-testid="confirm-sidebar-delete" disabled={deleting} onClick={confirmSidebarDelete}>
            {deleting && <LoaderCircle className="spin" />}确认删除
          </button>
        </div>
      </div>
    </Modal>}
  </div>
}
