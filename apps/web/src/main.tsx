import { createRoot } from 'react-dom/client'
import { useCallback, useEffect, useState } from 'react'
import { LoaderCircle, RotateCw } from 'lucide-react'
import { HttpError, unauthenticated, type Session } from './api'
import { Brand, ErrorNote } from './Shared'
import { Pair } from './Pair'
import { initTheme } from './theme'
import { Workspace } from './Workspace'
import './style.css'
import './workspace.css'
import './conversation.css'

// A QR invitation can provide a fragment, which is never sent to the server.
let invitation = new URLSearchParams(location.hash.slice(1)).get('code') || ''
if (invitation) history.replaceState(null, '', location.pathname)

initTheme()

function App() {
  const [session, setSession] = useState<Session>()
  const [screen, setScreen] = useState<'loading' | 'pair' | 'disconnected'>('loading')
  const [message, setMessage] = useState('')
  const unpair = useCallback((reason = '此浏览器的授权已失效，请重新配对。') => {
    setSession(undefined)
    setScreen('pair')
    setMessage(reason)
    history.replaceState(null, '', location.pathname)
  }, [])
  const refresh = useCallback((next: Session) => {
    invitation = ''
    setSession({ ...next, models: next.models ?? [], roots: next.roots ?? [] })
  }, [])
  const connect = useCallback(async () => {
    setScreen('loading')
    try {
      refresh(await unauthenticated<Session>('session'))
    } catch (e) {
      if (e instanceof HttpError && e.status === 401) unpair('')
      else setScreen('disconnected')
    }
  }, [refresh, unpair])
  useEffect(() => { void connect() }, [connect])
  if (session) return <Workspace key={session.device.id} session={session} refresh={refresh} unpair={unpair} />
  if (screen === 'pair') return <Pair paired={connect} initialCode={invitation} message={message} />
  return <main className="center">
    <Brand />
    {screen === 'loading' ? <LoaderCircle className="spin" aria-label="连接中" /> : <>
      <ErrorNote message="无法连接到 Mac，请确认服务已启动、网络可用且访问地址正确。" />
      <button className="secondary" onClick={connect}><RotateCw />重新连接</button>
    </>}
  </main>
}

createRoot(document.getElementById('root')!).render(<App />)
