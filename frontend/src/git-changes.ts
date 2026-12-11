import { useEffect, useRef, useState } from 'react'
import type { FolderChanges, RepoChanges, RpcConnection } from '@helico/protocol'
import { useCore } from './core-store'

type Kind = 'task' | 'conversation'
type Changes = RepoChanges[] | FolderChanges[]
type Listener = (changes: Changes) => void
const feeds = new WeakMap<RpcConnection, Map<string, ReturnType<typeof createFeed>>>()

function createFeed(rpc: RpcConnection, kind: Kind, id: string, onEmpty: () => void) {
  const listeners = new Set<Listener>()
  let snapshot: Changes | null = null
  let receivedAt = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let refreshBy = 0
  let reading = false
  let readAgain = false

  function refresh() {
    clearTimeout(timer)
    refreshBy = 0
    if (reading) {
      readAgain = true
      return
    }
    reading = true
    const request = kind === 'task' ? rpc.call('tasks.changes', { id }) : rpc.call('conversations.changes', { id })
    void request.catch(() => []).then((changes) => {
      reading = false
      if (!listeners.size) return
      snapshot = changes
      receivedAt = Date.now()
      for (const listener of listeners) listener(changes)
      if (readAgain) {
        readAgain = false
        refresh()
      }
    })
  }
  function schedule() {
    // Keep progress visible even when an agent keeps producing updates.
    const now = Date.now()
    if (!refreshBy) refreshBy = now + 2_000
    clearTimeout(timer)
    timer = setTimeout(refresh, Math.min(350, Math.max(0, refreshBy - now)))
  }
  function subscribe(listener: Listener) {
    listeners.add(listener)
    if (listeners.size === 1) {
      window.addEventListener('focus', schedule)
      refresh()
    } else if (snapshot) {
      listener(snapshot)
      // Opening an inspector after a quiet period must also pick up external edits.
      if (!reading && Date.now() - receivedAt >= 2_000) schedule()
    }
    return () => {
      listeners.delete(listener)
      if (listeners.size) return
      clearTimeout(timer)
      window.removeEventListener('focus', schedule)
      onEmpty()
    }
  }
  return { refresh, schedule, subscribe }
}

// Only mounted consumers retain a snapshot. Tasks and conversations can have
// different comparison bases even when they refer to the same checkout.
export function watchGitChanges(rpc: RpcConnection, kind: Kind, id: string, listener: Listener) {
  let pool = feeds.get(rpc)
  if (!pool) {
    pool = new Map()
    feeds.set(rpc, pool)
  }
  const key = `${kind}:${id}`
  let feed = pool.get(key)
  if (!feed) {
    feed = createFeed(rpc, kind, id, () => pool.delete(key))
    pool.set(key, feed)
  }
  return { refresh: feed.refresh, schedule: feed.schedule, unsubscribe: feed.subscribe(listener) }
}

type ChangeTriggers = { activity?: number; refresh?: number }
export function useGitChanges(kind: 'task', id: string | null, updatedAt: number, triggers?: ChangeTriggers): RepoChanges[] | null
export function useGitChanges(kind: 'conversation', id: string | null, updatedAt: number, triggers?: ChangeTriggers): FolderChanges[] | null
export function useGitChanges(kind: Kind, id: string | null, updatedAt: number, triggers?: ChangeTriggers): Changes | null
export function useGitChanges(kind: Kind, id: string | null, updatedAt: number, { activity = 0, refresh = 0 }: ChangeTriggers = {}): Changes | null {
  const rpc = useCore((s) => s.rpc)
  const revision = useCore((s) => s.gitRevision)
  const version = `${updatedAt}:${activity}:${revision}`
  const active = useRef<{ watch: ReturnType<typeof watchGitChanges>; version: string; refresh: number } | null>(null)
  const [result, setResult] = useState<{ rpc: RpcConnection; kind: Kind; id: string; changes: Changes } | null>(null)

  useEffect(() => {
    if (!rpc || !id) return
    const watch = watchGitChanges(rpc, kind, id, (changes) => setResult({ rpc, kind, id, changes }))
    active.current = { watch, version, refresh }
    return () => { active.current = null; watch.unsubscribe() }
  }, [rpc, kind, id])
  useEffect(() => {
    const entry = active.current
    if (!entry) return
    if (refresh !== entry.refresh) entry.watch.refresh()
    else if (version !== entry.version) entry.watch.schedule()
    entry.version = version
    entry.refresh = refresh
  }, [version, refresh])

  return result && result.rpc === rpc && result.kind === kind && result.id === id ? result.changes : null
}
