/*
 * Live updates for one workspace.
 *
 * Strategy (documented in docs/architecture.md):
 *  1. Open an EventSource on /api/w/{ws}/stream. Persisted events carry their
 *     database id; the browser resends it as Last-Event-ID when it reconnects
 *     by itself, and we pass it as ?last_event_id= when we open a new stream,
 *     so the server replays anything missed (or sends "resync").
 *  2. Each event invalidates the affected React Query caches. Frequent
 *     check.completed events are throttled to one refetch per 10 seconds.
 *  3. If the stream fails three times in a row, close it and fall back to
 *     polling every 15 seconds, retrying the stream every 60 seconds.
 *  4. When the browser reports offline, stop and show "Offline"; reconnect
 *     immediately when it comes back.
 * The header shows the real state; nothing claims "live" unless the stream is
 * open.
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { WorkspaceEvent } from '../api/types'
import { useSession } from './session'

export type LiveState = 'connecting' | 'live' | 'reconnecting' | 'polling' | 'offline'

type Ctx = {
  state: LiveState
  recent: WorkspaceEvent[]
  lastEventAt: number | null
  reconnect: () => void
}

const LiveContext = createContext<Ctx>({ state: 'connecting', recent: [], lastEventAt: null, reconnect: () => {} })

const POLL_MS = 15_000
const RETRY_STREAM_MS = 60_000
const CHECK_THROTTLE_MS = 10_000
const MAX_FAILURES = 3

function keysFor(kind: string): string[] {
  if (kind.startsWith('check.')) return ['overview', 'monitors', 'monitor']
  if (kind.startsWith('monitor.')) return ['overview', 'monitors', 'monitor', 'services']
  if (kind.startsWith('incident')) return ['overview', 'incidents', 'incident', 'monitors', 'monitor', 'notifications']
  if (kind.startsWith('notification')) return ['notifications', 'incident', 'alerts']
  if (kind.startsWith('status_')) return ['status-pages', 'status-page']
  if (kind.startsWith('demo.')) return ['demo', 'system']
  return ['overview']
}

export function LiveProvider({ ws, children }: { ws: string; children: ReactNode }) {
  const qc = useQueryClient()
  const { refresh } = useSession()
  const [state, setState] = useState<LiveState>(() => (navigator.onLine ? 'connecting' : 'offline'))
  const [recent, setRecent] = useState<WorkspaceEvent[]>([])
  const [lastEventAt, setLastEventAt] = useState<number | null>(null)
  const [generation, setGeneration] = useState(0)

  const lastId = useRef<number>(0)
  const pending = useRef<Set<string>>(new Set())
  const flushTimer = useRef<number | null>(null)
  const lastCheckFlush = useRef(0)

  const flush = useCallback(() => {
    flushTimer.current = null
    const keys = [...pending.current]
    pending.current.clear()
    for (const k of keys) void qc.invalidateQueries({ queryKey: ['w', ws, k] })
  }, [qc, ws])

  const schedule = useCallback(
    (kind: string) => {
      if (kind === 'check.completed') {
        const now = Date.now()
        if (now - lastCheckFlush.current < CHECK_THROTTLE_MS) return
        lastCheckFlush.current = now
      }
      keysFor(kind).forEach((k) => pending.current.add(k))
      pending.current.add('events')
      if (flushTimer.current === null) flushTimer.current = window.setTimeout(flush, 600)
    },
    [flush],
  )

  const reconnect = useCallback(() => setGeneration((g) => g + 1), [])

  useEffect(() => {
    let es: EventSource | null = null
    let failures = 0
    let pollTimer: number | null = null
    let retryTimer: number | null = null
    let disposed = false

    const stopPolling = () => {
      if (pollTimer !== null) window.clearInterval(pollTimer)
      pollTimer = null
    }
    const startPolling = () => {
      setState('polling')
      if (pollTimer === null) {
        pollTimer = window.setInterval(() => void qc.invalidateQueries({ queryKey: ['w', ws] }), POLL_MS)
      }
      if (retryTimer !== null) window.clearTimeout(retryTimer)
      retryTimer = window.setTimeout(() => {
        retryTimer = null
        // One more failure on the retry returns straight to polling.
        failures = MAX_FAILURES - 1
        open()
      }, RETRY_STREAM_MS)
    }

    function open() {
      if (disposed || !navigator.onLine) return
      es?.close()
      const url = `/api/w/${encodeURIComponent(ws)}/stream${lastId.current ? `?last_event_id=${lastId.current}` : ''}`
      es = new EventSource(url, { withCredentials: true })
      setState((s) => (s === 'polling' ? 'polling' : failures > 0 ? 'reconnecting' : 'connecting'))

      es.onopen = () => {
        failures = 0
        stopPolling()
        setState('live')
      }
      es.addEventListener('ready', () => {
        failures = 0
        stopPolling()
        setState('live')
        // Catch up on anything that changed while the stream was down.
        void qc.invalidateQueries({ queryKey: ['w', ws] })
      })
      es.addEventListener('resync', () => void qc.invalidateQueries({ queryKey: ['w', ws] }))
      es.addEventListener('session_expired', () => {
        es?.close()
        void refresh()
      })
      es.onmessage = (msg) => {
        let ev: WorkspaceEvent
        try {
          ev = JSON.parse(msg.data) as WorkspaceEvent
        } catch {
          return
        }
        if (ev.id && ev.id > lastId.current) lastId.current = ev.id
        setLastEventAt(Date.now())
        if (!ev.ephemeral && ev.id) setRecent((r) => [ev, ...r.filter((x) => x.id !== ev.id)].slice(0, 50))
        schedule(ev.kind)
      }
      es.onerror = () => {
        if (disposed) return
        failures++
        if (!navigator.onLine) {
          es?.close()
          setState('offline')
          return
        }
        const closed = es?.readyState === EventSource.CLOSED
        if (closed || failures >= MAX_FAILURES) {
          // The browser gave up (non-200, e.g. 401 or 429) or keeps failing.
          es?.close()
          // A refused stream is often an expired session: re-check it.
          if (closed) void refresh()
          startPolling()
          return
        }
        setState('reconnecting')
      }
    }

    const onOnline = () => {
      failures = 0
      open()
    }
    const onOffline = () => {
      es?.close()
      stopPolling()
      setState('offline')
    }
    window.addEventListener('online', onOnline)
    window.addEventListener('offline', onOffline)
    open()

    return () => {
      disposed = true
      es?.close()
      stopPolling()
      if (retryTimer !== null) window.clearTimeout(retryTimer)
      window.removeEventListener('online', onOnline)
      window.removeEventListener('offline', onOffline)
    }
  }, [ws, qc, refresh, schedule, generation])

  const value = useMemo(() => ({ state, recent, lastEventAt, reconnect }), [state, recent, lastEventAt, reconnect])
  return <LiveContext.Provider value={value}>{children}</LiveContext.Provider>
}

export function useLive(): Ctx {
  return useContext(LiveContext)
}

export const liveLabels: Record<LiveState, string> = {
  connecting: 'Connecting',
  live: 'Live',
  reconnecting: 'Reconnecting',
  polling: 'Polling every 15s',
  offline: 'Offline',
}
