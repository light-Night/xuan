import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { Check, Folder, FolderPlus, LoaderCircle, Monitor, ShieldCheck } from 'lucide-react'
import { errorText, type Session } from './api'
import { Countdown, ErrorNote, Modal } from './Shared'
import type { PageProps } from './Workspace'
import './projects.css'

type Root = Session['roots'][number]
type Change = { action: 'add' | 'read' | 'write' | 'revoke'; root?: string }
type Result = { id: string; status: 'pending' | 'approved' | 'denied' | 'failed' | 'expired'; expiresAt: string; root?: string }
const Refresh = createContext<(session: Session) => void>(() => {})

export function FolderManager({ api, session, refresh, children }: PageProps & {
  refresh: (session: Session) => void; children: ReactNode
}) {
  const [open, setOpen] = useState(false)
  useEffect(() => {
    const show = () => setOpen(true)
    window.addEventListener('xuan:manage-folders', show)
    return () => window.removeEventListener('xuan:manage-folders', show)
  }, [])
  return <Refresh.Provider value={refresh}>
    {children}
    {open && <Modal title="项目目录" close={() => setOpen(false)}>
      <FolderAccess api={api} session={session} />
    </Modal>}
  </Refresh.Provider>
}

export function ReadRequired() {
  return <div className="project-empty">
    <Monitor />
    <strong>此浏览器还没有读取权限</strong>
    <p>目录管理和项目会话需要「读取与检索」权限。</p>
    <p>请在 Mac 的 Xuan「浏览器配对」中撤销此设备，重新配对时勾选「读取与检索」，再确认配对。</p>
    <p>无需访问文件时，可以继续使用普通会话。</p>
  </div>
}

const failures = {
  denied: 'Mac 已取消本次请求，目录授权未更改。',
  expired: '请求已过期。请确认 Mac 上的 Xuan 菜单栏应用正在运行，再重新请求。',
  failed: '无法应用更改。请选择可访问的项目目录，避开主目录、Xuan 数据目录和符号链接。',
}

export function FolderAccess({ api, session, added }: PageProps & { added?: (root: Root) => void }) {
  const refresh = useContext(Refresh)
  const [change, setChange] = useState<Change>()
  const [pending, setPending] = useState<Result>()
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [confirm, setConfirm] = useState<Root>()
  const active = useRef(false)
  const current = useRef('')
  useEffect(() => {
    active.current = true
    return () => {
      active.current = false
      if (current.current) void api(`folder-requests/${current.current}`, 'DELETE').catch(() => {})
    }
  }, [api])

  async function request(next: Change) {
    setChange(next)
    setConfirm(undefined)
    setNotice('')
    setError('')
    try {
      let result = await api<Result>('folder-requests', 'POST', next)
      const path = `folder-requests/${result.id}`
      if (!active.current) {
        await api(path, 'DELETE')
        return
      }
      current.current = result.id
      setPending(result)
      while (result.status === 'pending') {
        await new Promise(resolve => setTimeout(resolve, 900))
        if (!active.current) return
        result = await api<Result>(path)
      }
      current.current = ''
      if (result.status !== 'approved') {
        setError(failures[result.status])
        return
      }
      const updated = await api<Session>('session')
      refresh(updated)
      const root = updated.roots.find(r => r.id === result.root)
      if (root && added) added(root)
      else setNotice(root ? `已选择「${root.name}」` : next.action === 'revoke' ? '已撤销目录授权' : '已更新目录权限')
    } catch (e) {
      setError(errorText(e))
      if (current.current) void api(`folder-requests/${current.current}`, 'DELETE').catch(() => {})
    } finally {
      current.current = ''
      setChange(undefined)
      setPending(undefined)
    }
  }

  if (!session.device.permissions.includes('read')) return <ReadRequired />
  return <div className="stack folder-access">
    {!session.roots.length ? <div className="project-empty">
      <FolderPlus />
      <strong>还没有授权的 Mac 文件夹</strong>
      <p>点击下方按钮，在 Mac 弹出的窗口中选择文件夹。<br />确认后即可在这里使用，无需刷新。</p>
    </div> : <>
      <div className="row apart"><h3><Monitor />Mac 已授权目录</h3><span className="hint">{session.roots.length} 个目录</span></div>
      <div className="folder-list">
        {session.roots.map(r => <div className="row folder-grant" key={r.id}>
          <Folder />
          <div><strong>{r.name || r.id}</strong><small>{r.writable ? '可申请写入' : '只读'}</small></div>
          {(r.writable || session.device.permissions.includes('write')) &&
            <button type="button" className="text-btn" disabled={!!change}
              onClick={() => request({ action: r.writable ? 'read' : 'write', root: r.id })}>
              {r.writable ? '设为只读' : '允许申请写入'}
            </button>}
          <button type="button" className="text-btn" disabled={!!change} onClick={() => setConfirm(r)}>撤销</button>
        </div>)}
      </div>
    </>}
    <p className="hint"><ShieldCheck />新增目录默认只读，写入仍需逐次审批。Mac 确认后，更改对所有已配对设备生效，并停止运行中的任务。</p>
    {change ? <div className="folder-wait" role="status">
      <p className="pending"><LoaderCircle className="spin" />{pending ? '等待 Mac 确认' : '正在连接 Mac…'}
        {pending && <Countdown until={pending.expiresAt}>{(_, time) => time}</Countdown>}
      </p>
      <p className="hint">请在运行 Xuan 的 Mac 上{change.action === 'add' ? '选择文件夹并授权' : '确认目录更改'}。未弹窗？请检查菜单栏应用是否正在运行。</p>
      <button type="button" className="text-btn" disabled={!pending} onClick={() => {
        void api(`folder-requests/${current.current}`, 'DELETE').catch(e => setError(errorText(e)))
      }}>取消请求</button>
    </div> : confirm ? <>
      <p>撤销「{confirm.name}」的访问权限？相关项目将不可用。不会删除本机文件或历史会话。</p>
      <div className="row apart">
        <button type="button" className="secondary" onClick={() => setConfirm(undefined)}>取消</button>
        <button type="button" className="danger" onClick={() => request({ action: 'revoke', root: confirm.id })}>请求撤销</button>
      </div>
    </> : <button type="button" className="primary" onClick={() => request({ action: 'add' })}>
      <FolderPlus />添加 Mac 文件夹
    </button>}
    {notice && <p className="pending" role="status"><Check />{notice}</p>}
    <ErrorNote message={error} />
  </div>
}
