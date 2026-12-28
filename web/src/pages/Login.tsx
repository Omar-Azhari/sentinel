import { useEffect, useState, type FormEvent } from 'react'
import { Navigate, useNavigate, useSearchParams } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { CircleAlert } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { roleLabel, useSession } from '../lib/session'
import { Logo } from '../components/Shell'
import type { Role } from '../api/types'

type PublicConfig = {
  environment: string
  demo_mode: boolean
  demo_accounts: { email: string; name: string; role: Role; workspace: string }[]
}

const DEMO_PASSWORD = 'sentinel-demo'

export function LoginPage() {
  const { state, login } = useSession()
  const [params] = useSearchParams()
  const nav = useNavigate()
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const config = useQuery({
    queryKey: ['public-config'],
    queryFn: () => api.get<PublicConfig>('/api/public/config'),
    staleTime: Infinity,
  })
  useEffect(() => {
    document.title = 'Sign in · Sentinel'
  }, [])

  const next = params.get('next')
  const safeNext = next && next.startsWith('/') && !next.startsWith('//') ? next : '/'
  if (state.status === 'authed') return <Navigate to={safeNext} replace />

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    setBusy(true)
    try {
      await login(email.trim(), password)
      nav(safeNext, { replace: true })
    } catch (err) {
      if (err instanceof ApiError && err.status === 429) {
        setError(`Too many sign-in attempts. Try again in ${err.retryAfter ?? 60} seconds.`)
      } else if (err instanceof ApiError && err.code === 'invalid_credentials') {
        setError('That email and password do not match an account.')
      } else if (err instanceof ApiError) {
        setError(err.message)
      } else {
        setError('Sign-in failed. Try again.')
      }
    } finally {
      setBusy(false)
    }
  }

  const expired = state.status === 'anon' && state.reason === 'expired'
  return (
    <div className="login">
      <section className="login-side" aria-label="About Sentinel">
        <div className="brand" style={{ fontSize: 16, padding: 0 }}>
          <Logo size={24} /> Sentinel
        </div>
        <div className="stack" style={{ maxWidth: 440, gap: 12 }}>
          <h2 style={{ fontSize: 20 }}>Uptime checks, incident response and customer status updates</h2>
          <p className="muted">
            Sentinel checks HTTP endpoints from several regions, opens one incident when failures are confirmed,
            notifies on-call and keeps customers updated through a public status page.
          </p>
        </div>
        <dl className="kv" style={{ maxWidth: 440 }}>
          <dt>Checks</dt>
          <dd>HTTP(S) with DNS, connect, TLS and server timings</dd>
          <dt>Incidents</dt>
          <dd>Confirmed by consecutive failures; one per monitor</dd>
          <dt>Status</dt>
          <dd>Drafted privately, published deliberately</dd>
        </dl>
      </section>
      <section className="login-form">
        <form onSubmit={submit} noValidate aria-labelledby="signin-title">
          <div className="stack" style={{ gap: 4 }}>
            <h1 id="signin-title">Sign in</h1>
            <p className="muted" style={{ fontSize: 13 }}>
              Use your Sentinel account.
            </p>
          </div>
          {expired && (
            <div className="banner warning" role="status">
              <CircleAlert size={16} aria-hidden />
              <div>Your session ended. Sign in again to continue.</div>
            </div>
          )}
          <div className="field">
            <label htmlFor="email">Email</label>
            <input
              id="email"
              className="input"
              type="email"
              autoComplete="username"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              required
              aria-invalid={!!error}
            />
          </div>
          <div className="field">
            <label htmlFor="password">Password</label>
            <input
              id="password"
              className="input"
              type="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              required
              aria-invalid={!!error}
              aria-describedby={error ? 'login-error' : undefined}
            />
          </div>
          {error && (
            <div className="field">
              <div className="error" id="login-error" role="alert">
                <CircleAlert size={12} aria-hidden /> {error}
              </div>
            </div>
          )}
          <button className="btn primary" type="submit" disabled={busy || !email || !password} style={{ height: 36 }}>
            {busy ? 'Signing in…' : 'Sign in'}
          </button>
          {config.data?.demo_mode && config.data.demo_accounts.length > 0 && (
            <div className="stack" style={{ gap: 8, marginTop: 8 }}>
              <div className="row between">
                <h2 style={{ fontSize: 13 }}>Demo accounts</h2>
                <span className="faint" style={{ fontSize: 12 }}>
                  password <code>{DEMO_PASSWORD}</code>
                </span>
              </div>
              <div className="demo-accounts">
                {config.data.demo_accounts.map((a) => (
                  <button
                    type="button"
                    key={a.email + a.workspace}
                    onClick={() => {
                      setEmail(a.email)
                      setPassword(DEMO_PASSWORD)
                    }}
                    aria-label={`Fill in ${a.name}, ${roleLabel[a.role]} in ${a.workspace}`}
                  >
                    <span style={{ minWidth: 0 }}>
                      <span style={{ display: 'block' }}>{a.name}</span>
                      <span className="muted mono" style={{ fontSize: 12 }}>
                        {a.email}
                      </span>
                    </span>
                    <span className="muted" style={{ fontSize: 12, textAlign: 'right' }}>
                      {roleLabel[a.role]}
                      <br />
                      {a.workspace}
                    </span>
                  </button>
                ))}
              </div>
              <p className="faint" style={{ fontSize: 12 }}>
                Demo mode: the workspace holds synthetic data for fictional services. Never enabled in production.
              </p>
            </div>
          )}
        </form>
      </section>
    </div>
  )
}
