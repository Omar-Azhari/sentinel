import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useSearchParams } from 'react-router'
import type { Role, Window, WorkspaceInfo } from '../api/types'
import { roleAtLeast } from './session'

type Ctx = {
  ws: string
  info: WorkspaceInfo | undefined
  role: Role
  tz: string
  can: (min: Role) => boolean
}

const WorkspaceContext = createContext<Ctx | null>(null)

export function WorkspaceProvider({
  ws,
  role,
  info,
  children,
}: {
  ws: string
  role: Role
  info: WorkspaceInfo | undefined
  children: ReactNode
}) {
  const value = useMemo<Ctx>(
    () => ({
      ws,
      info,
      role: info?.role ?? role,
      tz: info?.workspace.display_timezone ?? 'UTC',
      can: (min: Role) => roleAtLeast(info?.role ?? role, min),
    }),
    [ws, role, info],
  )
  return <WorkspaceContext.Provider value={value}>{children}</WorkspaceContext.Provider>
}

export function useWorkspace(): Ctx {
  const ctx = useContext(WorkspaceContext)
  if (!ctx) throw new Error('useWorkspace outside WorkspaceProvider')
  return ctx
}

const WINDOWS: Window[] = ['1h', '24h', '7d']
const PERIOD_KEY = 'sentinel.period'

/** usePeriod keeps the selected window in the URL (shareable) and remembers it. */
export function usePeriod(): [Window, (w: Window) => void] {
  const [params, setParams] = useSearchParams()
  const fromUrl = params.get('window') as Window | null
  const stored = (typeof localStorage !== 'undefined' ? localStorage.getItem(PERIOD_KEY) : null) as Window | null
  const period: Window =
    fromUrl && WINDOWS.includes(fromUrl) ? fromUrl : stored && WINDOWS.includes(stored) ? stored : '24h'
  const set = useCallback(
    (w: Window) => {
      localStorage.setItem(PERIOD_KEY, w)
      setParams(
        (p) => {
          const next = new URLSearchParams(p)
          next.set('window', w)
          return next
        },
        { replace: true },
      )
    },
    [setParams],
  )
  return [period, set]
}

export const periodLabels: Record<Window, string> = { '1h': 'Last hour', '24h': 'Last 24 hours', '7d': 'Last 7 days' }

/* Freshness: pages report when their primary data last loaded; the header shows it. */
type FreshCtx = {
  updatedAt: number | null
  report: (t: number | null) => void
  usesPeriod: boolean
  setUsesPeriod: (v: boolean) => void
}
const FreshnessContext = createContext<FreshCtx>({
  updatedAt: null,
  report: () => {},
  usesPeriod: false,
  setUsesPeriod: () => {},
})

export function FreshnessProvider({ children }: { children: ReactNode }) {
  const [updatedAt, setUpdatedAt] = useState<number | null>(null)
  const [usesPeriod, setUsesPeriod] = useState(false)
  const value = useMemo(() => ({ updatedAt, report: setUpdatedAt, usesPeriod, setUsesPeriod }), [updatedAt, usesPeriod])
  return <FreshnessContext.Provider value={value}>{children}</FreshnessContext.Provider>
}

export function useFreshness() {
  return useContext(FreshnessContext)
}

/** useReportFreshness publishes a page's dataUpdatedAt to the header. */
export function useReportFreshness(updatedAt: number | undefined, period = false) {
  const { report, setUsesPeriod } = useContext(FreshnessContext)
  useEffect(() => {
    report(updatedAt && updatedAt > 0 ? updatedAt : null)
  }, [updatedAt, report])
  useEffect(() => {
    setUsesPeriod(period)
    return () => setUsesPeriod(false)
  }, [period, setUsesPeriod])
}

/** useNow re-renders every interval so relative times stay current. */
export function useNow(intervalMs = 5000): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), intervalMs)
    return () => window.clearInterval(t)
  }, [intervalMs])
  return now
}
