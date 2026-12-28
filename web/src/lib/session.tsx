import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api, ApiError, onUnauthenticated, setCsrfToken } from '../api/client'
import type { Role, Session } from '../api/types'

type State =
  { status: 'loading' } | { status: 'anon'; reason?: 'expired' | 'signed_out' } | { status: 'authed'; session: Session }

type Ctx = {
  state: State
  login: (email: string, password: string) => Promise<Session>
  logout: () => Promise<void>
  refresh: () => Promise<void>
}

const SessionContext = createContext<Ctx | null>(null)

export function SessionProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<State>({ status: 'loading' })
  const qc = useQueryClient()

  const apply = useCallback((s: Session) => {
    setCsrfToken(s.csrf_token)
    setState({ status: 'authed', session: s })
  }, [])

  const refresh = useCallback(async () => {
    try {
      apply(await api.get<Session>('/api/auth/session'))
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setCsrfToken(null)
        setState((prev) => ({ status: 'anon', reason: prev.status === 'authed' ? 'expired' : undefined }))
      } else {
        // API unreachable: keep trying quietly; the shell shows an offline state.
        setState((prev) => (prev.status === 'loading' ? { status: 'anon' } : prev))
      }
    }
  }, [apply])

  useEffect(() => {
    // Initial session fetch; state changes only after the request settles.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    void refresh()
  }, [refresh])

  useEffect(
    () =>
      onUnauthenticated(() => {
        setCsrfToken(null)
        qc.clear()
        setState((prev) => (prev.status === 'authed' ? { status: 'anon', reason: 'expired' } : prev))
      }),
    [qc],
  )

  const login = useCallback(
    async (email: string, password: string) => {
      const s = await api.post<Session>('/api/auth/login', { email, password })
      qc.clear()
      apply(s)
      return s
    },
    [apply, qc],
  )

  const logout = useCallback(async () => {
    try {
      await api.post('/api/auth/logout')
    } finally {
      setCsrfToken(null)
      qc.clear()
      setState({ status: 'anon', reason: 'signed_out' })
    }
  }, [qc])

  const value = useMemo(() => ({ state, login, logout, refresh }), [state, login, logout, refresh])
  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>
}

export function useSession(): Ctx {
  const ctx = useContext(SessionContext)
  if (!ctx) throw new Error('useSession outside SessionProvider')
  return ctx
}

const rank: Record<Role, number> = { viewer: 1, engineer: 2, owner: 3 }

export function roleAtLeast(role: Role | undefined, min: Role): boolean {
  return !!role && rank[role] >= rank[min]
}

export const roleLabel: Record<Role, string> = { owner: 'Owner', engineer: 'Engineer', viewer: 'Viewer' }

/** needs returns the reason an action is disabled for the role, or undefined. */
export function needs(role: Role | undefined, min: Role): string | undefined {
  if (roleAtLeast(role, min)) return undefined
  return min === 'owner'
    ? 'Only workspace owners can do this.'
    : 'Viewers have read-only access. Ask an owner for the Engineer role.'
}
