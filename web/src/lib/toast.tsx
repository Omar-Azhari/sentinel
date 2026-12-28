import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from 'react'
import { CircleAlert, CircleCheck, X } from 'lucide-react'
import { ApiError } from '../api/client'

type Toast = { id: number; kind: 'success' | 'error'; text: string; detail?: string }
type Ctx = { success: (text: string) => void; error: (err: unknown, fallback?: string) => void }

const ToastContext = createContext<Ctx | null>(null)
let seq = 0

export function errorText(err: unknown, fallback = 'Something went wrong.'): { text: string; detail?: string } {
  if (err instanceof ApiError) {
    const fieldMsgs = Object.values(err.fields)
    return {
      text: err.message || fallback,
      detail: [fieldMsgs.length ? fieldMsgs.join(' ') : '', err.requestId ? `Reference ${err.requestId}` : '']
        .filter(Boolean)
        .join(' · '),
    }
  }
  if (err instanceof Error) return { text: err.message || fallback }
  return { text: fallback }
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([])
  const dismiss = useCallback((id: number) => setToasts((t) => t.filter((x) => x.id !== id)), [])
  const push = useCallback(
    (t: Omit<Toast, 'id'>) => {
      const id = ++seq
      setToasts((list) => [...list.slice(-3), { ...t, id }])
      window.setTimeout(() => dismiss(id), t.kind === 'error' ? 9000 : 4500)
    },
    [dismiss],
  )
  const value = useMemo<Ctx>(
    () => ({
      success: (text) => push({ kind: 'success', text }),
      error: (err, fallback) => push({ kind: 'error', ...errorText(err, fallback) }),
    }),
    [push],
  )
  return (
    <ToastContext.Provider value={value}>
      {children}
      <div className="toasts" role="region" aria-label="Notifications">
        <div aria-live="polite" className="stack" style={{ gap: 8 }}>
          {toasts.map((t) => (
            <div key={t.id} className={`toast ${t.kind}`} role={t.kind === 'error' ? 'alert' : 'status'}>
              {t.kind === 'error' ? (
                <CircleAlert size={16} color="var(--destructive)" aria-hidden />
              ) : (
                <CircleCheck size={16} color="var(--positive)" aria-hidden />
              )}
              <div>
                <div>{t.text}</div>
                {t.detail && (
                  <div className="muted" style={{ fontSize: 12, marginTop: 2 }}>
                    {t.detail}
                  </div>
                )}
              </div>
              <button
                className="btn ghost sm icon close"
                onClick={() => dismiss(t.id)}
                aria-label="Dismiss notification"
              >
                <X size={14} aria-hidden />
              </button>
            </div>
          ))}
        </div>
      </div>
    </ToastContext.Provider>
  )
}

export function useToast(): Ctx {
  const ctx = useContext(ToastContext)
  if (!ctx) throw new Error('useToast outside ToastProvider')
  return ctx
}
