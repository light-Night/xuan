import { useEffect, useState } from 'react'
import type { Client, Session, Snapshot, StreamEvent, Task } from './api'

export function applyEvent(tasks: Task[], event: StreamEvent): Task[] {
  if (event.type === 'deleted') {
    return tasks.filter(task => task.id !== event.taskId)
  }
  const index = tasks.findIndex(task => task.id === event.taskId)
  if (index < 0) return event.type === 'task' ? [event.task, ...tasks] : tasks
  const result = tasks.slice()
  const previous = tasks[index]
  result[index] = event.type === 'task'
    ? event.task
    : event.type === 'thinking'
      ? { ...previous, thinking: (previous.thinking || '') + event.text }
      : { ...previous, answer: (previous.answer || '') + event.text }
  return result
}

export function useTasks(api: Client, refresh: (session: Session) => void) {
  const [tasks, setTasks] = useState<Task[]>([])
  const [connection, setConnection] = useState<'connecting' | 'online' | 'retry'>('connecting')
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    let closed = false
    let stream: EventSource | undefined
    let timer: ReturnType<typeof setTimeout>
    const retry = () => {
      if (closed) return
      closed = true
      stream?.close()
      setConnection('retry')
      timer = setTimeout(() => setAttempt(n => n + 1), 1800)
    }
    async function connect() {
      // Fetch the authoritative snapshot and its cursor together. Never
      // replay a user action, even if a POST failed while going offline.
      if (attempt > 0) {
        const session = await api<Session>('session')
        if (closed) return
        refresh(session)
      }
      const snapshot = await api<Snapshot>('tasks')
      if (closed) return
      let cursor = snapshot.seq
      setTasks(snapshot.tasks ?? [])
      stream = new EventSource(`/api/events?after=${cursor}`)
      stream.onopen = () => { if (!closed) setConnection('online') }
      stream.onerror = retry
      stream.onmessage = message => {
        if (closed) return
        try {
          const event: StreamEvent = JSON.parse(message.data)
          if (event.seq <= cursor) return
          cursor = event.seq
          setTasks(current => applyEvent(current, event))
        } catch {
          retry()
        }
      }
    }
    connect().catch(retry)
    function resume() { setAttempt(n => n + 1) }
    function onPageShow(event: PageTransitionEvent) { if (event.persisted) resume() }
    window.addEventListener('online', resume)
    window.addEventListener('pageshow', onPageShow)
    return () => {
      closed = true
      clearTimeout(timer)
      stream?.close()
      window.removeEventListener('online', resume)
      window.removeEventListener('pageshow', onPageShow)
    }
  }, [api, refresh, attempt])

  function addTask(task: Task) {
    setTasks(current => current.some(t => t.id === task.id) ? current : [task, ...current])
  }
  function removeTasks(ids: string[]) {
    if (!ids.length) return
    const removed = new Set(ids)
    setTasks(current => current.filter(t => !removed.has(t.id)))
  }
  return { tasks, connection, addTask, removeTasks }
}
