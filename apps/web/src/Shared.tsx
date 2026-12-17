import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Check, CircleAlert, Copy, FileText, X } from 'lucide-react'
import type { Citation, Session } from './api'

export function Brand() {
  return <div className="brand"><img alt="" width="34" height="34" src="/xuan.svg" />Xuan</div>
}

export function ErrorNote({ message }: { message: string }) {
  return message && <p className="error" role="alert"><CircleAlert size={17} />{message}</p>
}

export function Modal({ title, close, children }: {
  title: string; close: () => void; children: ReactNode
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const dialog = ref.current!
    dialog.showModal()
    return () => dialog.close()
  }, [])
  return <dialog ref={ref} aria-labelledby="modal-title" onCancel={close}
    onClick={e => { if (e.target === ref.current) close() }}>
    <section className="modal">
      <header>
        <h2 id="modal-title">{title}</h2>
        <button className="icon" aria-label="关闭" onClick={close}><X /></button>
      </header>
      {children}
    </section>
  </dialog>
}

export function Countdown({ until, children }: {
  until: string
  children: (expired: boolean, remaining: string) => ReactNode
}) {
  const [now, setNow] = useState(Date.now)
  const seconds = Math.max(0, Math.ceil((Date.parse(until) - now) / 1000))
  const done = !seconds
  useEffect(() => {
    if (done) return
    const interval = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(interval)
  }, [done])
  return children(done, `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`)
}

export function CopyButton({ text }: { text: string }) {
  const [status, setStatus] = useState('')
  useEffect(() => {
    if (!status) return
    const timeout = setTimeout(() => setStatus(''), 2200)
    return () => clearTimeout(timeout)
  }, [status])
  return <button className="text-btn" onClick={async () => {
    try {
      await navigator.clipboard.writeText(text)
      setStatus('已复制')
    } catch {
      setStatus('请手动复制')
    }
  }}>{status === '已复制' ? <Check /> : <Copy />}{status || '复制'}</button>
}

export function Citations({ items, session }: { items: Citation[]; session: Session }) {
  return <div className="citations">
    {items.map(({ root, path, paragraph, text }, i) =>
      <article key={`${root}/${path}:${paragraph}-${i}`}>
        <h3><FileText />{session.roots.find(r => r.id === root)?.name ?? root} / {path}</h3>
        <p>{text}</p>
        <footer>第 {paragraph} 段<CopyButton text={`${root}/${path} · 第 ${paragraph} 段\n${text}`} /></footer>
      </article>)}
  </div>
}
