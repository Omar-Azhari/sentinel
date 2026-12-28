import { useState, type FormEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { CircleAlert, CircleCheck, Plus, Trash2 } from 'lucide-react'
import { mutations, useMonitor, useServices, useWsMutation } from '../api/hooks'
import { ApiError } from '../api/client'
import type { Monitor, MonitorInput, WorkspaceInfo } from '../api/types'
import { usePageTitle } from '../components/Shell'
import { Banner, ErrorState, Field, Panel, SkeletonBlock } from '../components/ui'
import { regionLabel } from '../lib/format'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useWorkspace } from '../lib/workspace'

type Form = {
  name: string
  service_id: string
  target_url: string
  method: 'GET' | 'HEAD'
  expected_status: string
  interval_seconds: string
  timeout_ms: string
  degraded_threshold_ms: string
  failure_threshold: string
  recovery_threshold: string
  regions: string[]
  follow_redirects: boolean
  headers: { k: string; v: string }[]
  auth_header_name: string
  auth_header_value: string
  clear_auth: boolean
  enabled: boolean
}

function validate(f: Form, minInterval: number): Record<string, string> {
  const e: Record<string, string> = {}
  if (!f.name.trim()) e.name = 'Enter a name.'
  else if (f.name.length > 120) e.name = 'Use 120 characters or fewer.'
  try {
    const u = new URL(f.target_url.trim())
    if (u.protocol !== 'http:' && u.protocol !== 'https:') e.target_url = 'Use an http:// or https:// URL.'
    else if (u.username || u.password) e.target_url = 'Remove credentials from the URL; use an auth header instead.'
  } catch {
    e.target_url = 'Enter a full URL, for example https://api.example.com/health.'
  }
  const iv = Number(f.interval_seconds)
  if (!Number.isInteger(iv) || iv < minInterval || iv > 86400)
    e.interval_seconds = `Use a whole number of seconds from ${minInterval} to 86400.`
  const to = Number(f.timeout_ms)
  if (!Number.isInteger(to) || to < 500 || to > 30000) e.timeout_ms = 'Use 500 to 30000 ms.'
  else if (!e.interval_seconds && to >= iv * 1000) e.timeout_ms = 'The timeout must be shorter than the interval.'
  const dg = Number(f.degraded_threshold_ms)
  if (!Number.isInteger(dg) || dg < 50) e.degraded_threshold_ms = 'Use at least 50 ms.'
  else if (!e.timeout_ms && dg >= to) e.degraded_threshold_ms = 'Must be below the timeout.'
  for (const k of ['failure_threshold', 'recovery_threshold'] as const) {
    const n = Number(f[k])
    if (!Number.isInteger(n) || n < 1 || n > 10) e[k] = 'Use 1 to 10 consecutive checks.'
  }
  const codes = f.expected_status.split(/[\s,]+/).filter(Boolean)
  if (!codes.length || codes.some((c) => !/^[1-5]\d\d$/.test(c)))
    e.expected_status = 'List HTTP status codes, for example 200, 204.'
  if (!f.regions.length) e.regions = 'Choose at least one region.'
  return e
}

function fromMonitor(m: Monitor): Form {
  return {
    name: m.name,
    service_id: m.service_id ?? '',
    target_url: m.target_url,
    method: m.method,
    expected_status: m.expected_status.join(', '),
    interval_seconds: String(m.interval_seconds),
    timeout_ms: String(m.timeout_ms),
    degraded_threshold_ms: String(m.degraded_threshold_ms),
    failure_threshold: String(m.failure_threshold),
    recovery_threshold: String(m.recovery_threshold),
    regions: m.regions,
    follow_redirects: m.follow_redirects,
    headers: Object.entries(m.config.headers ?? {}).map(([k, v]) => ({ k, v })),
    auth_header_name: m.auth_header_name ?? '',
    auth_header_value: '',
    clear_auth: false,
    enabled: m.enabled,
  }
}

function defaults(info: WorkspaceInfo): Form {
  return {
    name: '',
    service_id: '',
    target_url: '',
    method: 'GET',
    expected_status: '200',
    interval_seconds: String(Math.max(60, info.min_interval_seconds)),
    timeout_ms: '10000',
    degraded_threshold_ms: '1000',
    failure_threshold: '3',
    recovery_threshold: '2',
    regions: info.regions.slice(0, 2),
    follow_redirects: true,
    headers: [],
    auth_header_name: '',
    auth_header_value: '',
    clear_auth: false,
    enabled: true,
  }
}

export function MonitorFormPage() {
  const { id } = useParams()
  const { ws, info, role } = useWorkspace()
  const existing = useMonitor(id)
  usePageTitle(id ? `Edit ${existing.data?.monitor.name ?? 'monitor'}` : 'Create monitor', [
    { label: 'Monitors', to: `/w/${ws}/monitors` },
  ])
  const reason = needs(role, 'engineer')
  if (reason) {
    return (
      <div className="page" style={{ maxWidth: 760 }}>
        <Banner tone="info" title="Read-only access">
          {reason}
        </Banner>
        <Link to={`/w/${ws}/monitors`} className="btn" style={{ alignSelf: 'flex-start' }}>
          Back to monitors
        </Link>
      </div>
    )
  }
  if (id && existing.isError)
    return (
      <div className="page">
        <Panel>
          <ErrorState error={existing.error} onRetry={() => void existing.refetch()} />
        </Panel>
      </div>
    )
  const m = existing.data?.monitor
  const initial = id ? (m ? fromMonitor(m) : null) : info ? defaults(info) : null
  if (!initial)
    return (
      <div className="page" style={{ maxWidth: 880 }}>
        <SkeletonBlock height={420} />
      </div>
    )
  return <MonitorFormBody key={id ?? 'new'} id={id} initial={initial} />
}

function MonitorFormBody({ id, initial }: { id: string | undefined; initial: Form }) {
  const editing = !!id
  const { ws, info } = useWorkspace()
  const existing = useMonitor(id)
  const services = useServices()
  const nav = useNavigate()
  const toast = useToast()
  const minInterval = info?.min_interval_seconds ?? 30
  const regions = info?.regions ?? ['syd']

  const [form, setForm] = useState<Form>(initial)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [submitted, setSubmitted] = useState(false)
  const [serverError, setServerError] = useState<unknown>(null)
  const [urlCheck, setUrlCheck] = useState<{ ok: boolean; message?: string; note?: string } | null>(null)

  const create = useWsMutation(mutations.createMonitor)
  const update = useWsMutation(mutations.updateMonitor)
  const checkUrl = useWsMutation(mutations.validateTarget)
  const busy = create.isPending || update.isPending

  const set = <K extends keyof Form>(k: K, v: Form[K]) => {
    const next = { ...form, [k]: v }
    setForm(next)
    if (submitted) setErrors(validate(next, minInterval))
    if (k === 'target_url') setUrlCheck(null)
  }

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setSubmitted(true)
    setServerError(null)
    const errs = validate(form, minInterval)
    setErrors(errs)
    if (Object.keys(errs).length) {
      const first = Object.keys(errs)[0]
      document.getElementById(`mf-${first}`)?.focus()
      return
    }
    const body: MonitorInput = {
      name: form.name.trim(),
      service_id: form.service_id || null,
      target_url: form.target_url.trim(),
      method: form.method,
      expected_status: form.expected_status
        .split(/[\s,]+/)
        .filter(Boolean)
        .map(Number),
      interval_seconds: Number(form.interval_seconds),
      timeout_ms: Number(form.timeout_ms),
      degraded_threshold_ms: Number(form.degraded_threshold_ms),
      failure_threshold: Number(form.failure_threshold),
      recovery_threshold: Number(form.recovery_threshold),
      regions: form.regions,
      follow_redirects: form.follow_redirects,
      headers: Object.fromEntries(form.headers.filter((h) => h.k.trim()).map((h) => [h.k.trim(), h.v])),
      enabled: form.enabled,
    }
    if (form.clear_auth) body.clear_auth_header = true
    else if (form.auth_header_name.trim()) {
      body.auth_header_name = form.auth_header_name.trim()
      if (form.auth_header_value) body.auth_header_value = form.auth_header_value
    }
    const onError = (err: unknown) => {
      if (err instanceof ApiError && err.status === 422 && Object.keys(err.fields).length) {
        setErrors(err.fields)
        document.getElementById(`mf-${Object.keys(err.fields)[0]}`)?.focus()
      }
      setServerError(err)
    }
    if (editing && id) {
      update.mutate(
        { id, body },
        {
          onSuccess: () => {
            toast.success('Monitor saved. Changes apply from the next scheduled check.')
            nav(`/w/${ws}/monitors/${id}`)
          },
          onError,
        },
      )
    } else {
      create.mutate(body, {
        onSuccess: (d) => {
          toast.success(`${d.monitor.name} created. The first check runs within ${d.monitor.interval_seconds} seconds.`)
          nav(`/w/${ws}/monitors/${d.monitor.id}`)
        },
        onError,
      })
    }
  }

  const err = (k: string) => errors[k]
  const aria = (k: string, hint = true) => ({
    id: `mf-${k}`,
    'aria-invalid': !!errors[k] || undefined,
    'aria-describedby': errors[k] ? `mf-${k}-error` : hint ? `mf-${k}-hint` : undefined,
  })

  return (
    <div className="page" style={{ maxWidth: 880 }}>
      <form onSubmit={submit} noValidate className="stack" aria-label={editing ? 'Edit monitor' : 'Create monitor'}>
        {serverError !== null &&
          !(
            serverError instanceof ApiError &&
            serverError.status === 422 &&
            Object.keys(serverError.fields).length
          ) && (
            <Banner tone="danger" title="Could not save the monitor">
              {serverError instanceof Error ? serverError.message : 'Unexpected error.'}
            </Banner>
          )}
        {submitted && Object.keys(errors).length > 0 && (
          <Banner
            tone="danger"
            title={`${Object.keys(errors).length} field${Object.keys(errors).length === 1 ? ' needs' : 's need'} attention`}
          />
        )}
        <Panel title="Endpoint">
          <div className="form-grid">
            <Field
              label="Name"
              htmlFor="mf-name"
              error={err('name')}
              hint="Shown in alerts. Not shown on the public status page."
            >
              <input
                className="input"
                {...aria('name')}
                value={form.name}
                onChange={(e) => set('name', e.target.value)}
                maxLength={120}
              />
            </Field>
            <Field
              label="Service"
              htmlFor="mf-service_id"
              error={err('service_id')}
              hint="Groups monitors for the health matrix and status page."
            >
              <select
                className="select"
                {...aria('service_id')}
                value={form.service_id}
                onChange={(e) => set('service_id', e.target.value)}
              >
                <option value="">No service</option>
                {services.data?.items.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            </Field>
            <Field
              className="full"
              label="URL"
              htmlFor="mf-target_url"
              error={err('target_url')}
              hint="HTTP(S) only. Private, loopback, link-local and cloud metadata addresses are refused, including after DNS resolution and redirects."
            >
              <div className="row url-row">
                <input
                  className="input mono"
                  style={{ flex: 1 }}
                  {...aria('target_url')}
                  value={form.target_url}
                  onChange={(e) => set('target_url', e.target.value)}
                  placeholder="https://api.example.com/health"
                  inputMode="url"
                  spellCheck={false}
                />
                <select
                  className="select"
                  aria-label="Method"
                  value={form.method}
                  onChange={(e) => set('method', e.target.value as Form['method'])}
                  style={{ width: 92 }}
                >
                  <option>GET</option>
                  <option>HEAD</option>
                </select>
                <button
                  type="button"
                  className="btn"
                  disabled={!form.target_url || checkUrl.isPending}
                  onClick={() =>
                    checkUrl.mutate(form.target_url.trim(), { onSuccess: setUrlCheck, onError: (e) => toast.error(e) })
                  }
                >
                  {checkUrl.isPending ? 'Checking…' : 'Check URL'}
                </button>
              </div>
              {urlCheck && (
                <div
                  className={urlCheck.ok ? 'hint' : 'error'}
                  role="status"
                  style={{ display: 'flex', gap: 4, alignItems: 'center' }}
                >
                  {urlCheck.ok ? (
                    <CircleCheck size={12} color="var(--positive)" aria-hidden />
                  ) : (
                    <CircleAlert size={12} aria-hidden />
                  )}
                  {urlCheck.ok ? 'Allowed by the egress policy.' : urlCheck.message}
                  {urlCheck.note && <span className="faint"> {urlCheck.note}</span>}
                </div>
              )}
            </Field>
            <Field
              label="Expected status codes"
              htmlFor="mf-expected_status"
              error={err('expected_status')}
              hint="Any other status counts as a failure."
            >
              <input
                className="input mono"
                {...aria('expected_status')}
                value={form.expected_status}
                onChange={(e) => set('expected_status', e.target.value)}
              />
            </Field>
            <div className="field">
              <span className="label">Redirects</span>
              <label className="checkbox">
                <input
                  type="checkbox"
                  checked={form.follow_redirects}
                  onChange={(e) => set('follow_redirects', e.target.checked)}
                />
                <span>
                  Follow up to 5 redirects
                  <span className="hint" style={{ display: 'block' }}>
                    Each hop is checked against the egress policy.
                  </span>
                </span>
              </label>
            </div>
          </div>
        </Panel>

        <Panel title="Schedule and thresholds">
          <div className="form-grid">
            <Field
              label="Interval (seconds)"
              htmlFor="mf-interval_seconds"
              error={err('interval_seconds')}
              hint={`Minimum ${minInterval}s in this environment.`}
            >
              <input
                className="input num"
                type="number"
                min={minInterval}
                {...aria('interval_seconds')}
                value={form.interval_seconds}
                onChange={(e) => set('interval_seconds', e.target.value)}
              />
            </Field>
            <Field
              label="Timeout (ms)"
              htmlFor="mf-timeout_ms"
              error={err('timeout_ms')}
              hint="Must be shorter than the interval."
            >
              <input
                className="input num"
                type="number"
                {...aria('timeout_ms')}
                value={form.timeout_ms}
                onChange={(e) => set('timeout_ms', e.target.value)}
              />
            </Field>
            <Field
              label="Degraded above (ms)"
              htmlFor="mf-degraded_threshold_ms"
              error={err('degraded_threshold_ms')}
              hint="Slower successful responses count as degraded, not down."
            >
              <input
                className="input num"
                type="number"
                {...aria('degraded_threshold_ms')}
                value={form.degraded_threshold_ms}
                onChange={(e) => set('degraded_threshold_ms', e.target.value)}
              />
            </Field>
            <div className="field">
              <span className="label" id="mf-regions-label">
                Regions
              </span>
              <div className="row wrap" role="group" aria-labelledby="mf-regions-label" id="mf-regions" tabIndex={-1}>
                {regions.map((r) => (
                  <label key={r} className="checkbox" style={{ marginRight: 12 }}>
                    <input
                      type="checkbox"
                      checked={form.regions.includes(r)}
                      onChange={(e) =>
                        set('regions', e.target.checked ? [...form.regions, r] : form.regions.filter((x) => x !== r))
                      }
                    />
                    {regionLabel(r)} <span className="faint mono">{r}</span>
                  </label>
                ))}
              </div>
              {err('regions') ? (
                <div className="error" role="alert">
                  <CircleAlert size={12} aria-hidden /> {err('regions')}
                </div>
              ) : (
                <div className="hint">Each region checks independently; the worst region sets the monitor status.</div>
              )}
            </div>
            <Field
              label="Open an incident after"
              htmlFor="mf-failure_threshold"
              error={err('failure_threshold')}
              hint="Consecutive failed checks in any region."
            >
              <input
                className="input num"
                type="number"
                min={1}
                max={10}
                {...aria('failure_threshold')}
                value={form.failure_threshold}
                onChange={(e) => set('failure_threshold', e.target.value)}
              />
            </Field>
            <Field
              label="Resolve after"
              htmlFor="mf-recovery_threshold"
              error={err('recovery_threshold')}
              hint="Consecutive passing checks in every region."
            >
              <input
                className="input num"
                type="number"
                min={1}
                max={10}
                {...aria('recovery_threshold')}
                value={form.recovery_threshold}
                onChange={(e) => set('recovery_threshold', e.target.value)}
              />
            </Field>
          </div>
        </Panel>

        <Panel title="Request headers">
          <div className="stack">
            {form.headers.map((h, i) => (
              <div className="row" key={i}>
                <input
                  className="input sm mono"
                  aria-label={`Header ${i + 1} name`}
                  placeholder="Header"
                  value={h.k}
                  onChange={(e) =>
                    set(
                      'headers',
                      form.headers.map((x, j) => (j === i ? { ...x, k: e.target.value } : x)),
                    )
                  }
                />
                <input
                  className="input sm mono"
                  style={{ flex: 1 }}
                  aria-label={`Header ${i + 1} value`}
                  placeholder="Value"
                  value={h.v}
                  onChange={(e) =>
                    set(
                      'headers',
                      form.headers.map((x, j) => (j === i ? { ...x, v: e.target.value } : x)),
                    )
                  }
                />
                <button
                  type="button"
                  className="btn ghost sm icon"
                  aria-label={`Remove header ${i + 1}`}
                  onClick={() =>
                    set(
                      'headers',
                      form.headers.filter((_, j) => j !== i),
                    )
                  }
                >
                  <Trash2 size={14} aria-hidden />
                </button>
              </div>
            ))}
            {err('headers') && (
              <div className="error" role="alert">
                <CircleAlert size={12} aria-hidden /> {err('headers')}
              </div>
            )}
            <div>
              <button
                type="button"
                className="btn sm"
                onClick={() => set('headers', [...form.headers, { k: '', v: '' }])}
                disabled={form.headers.length >= 10}
              >
                <Plus size={14} aria-hidden /> Add header
              </button>
              <span className="hint" style={{ marginLeft: 8, fontSize: 12, color: 'var(--text-muted)' }}>
                Plain headers are stored as typed. Put secrets in the auth header below.
              </span>
            </div>
            <div className="form-grid" style={{ marginTop: 8 }}>
              <Field
                label="Auth header name"
                htmlFor="mf-auth_header_name"
                error={err('auth_header_name')}
                hint="For example Authorization or X-Api-Key."
              >
                <input
                  className="input mono"
                  {...aria('auth_header_name')}
                  value={form.auth_header_name}
                  onChange={(e) => set('auth_header_name', e.target.value)}
                  disabled={form.clear_auth}
                />
              </Field>
              <Field
                label="Auth header value"
                htmlFor="mf-auth_header_value"
                error={err('auth_header_value')}
                hint={
                  existing.data?.monitor.auth_header_name
                    ? 'Stored encrypted. Leave blank to keep the current value.'
                    : 'Stored encrypted and never shown again.'
                }
              >
                <input
                  className="input mono"
                  type="password"
                  autoComplete="off"
                  {...aria('auth_header_value')}
                  value={form.auth_header_value}
                  onChange={(e) => set('auth_header_value', e.target.value)}
                  disabled={form.clear_auth}
                  placeholder={existing.data?.monitor.auth_header_name ? '••••••••' : ''}
                />
              </Field>
              {existing.data?.monitor.auth_header_name && (
                <label className="checkbox full">
                  <input
                    type="checkbox"
                    checked={form.clear_auth}
                    onChange={(e) => set('clear_auth', e.target.checked)}
                  />
                  Remove the stored auth header
                </label>
              )}
            </div>
          </div>
        </Panel>

        <div className="row between wrap">
          <label className="checkbox">
            <input type="checkbox" checked={form.enabled} onChange={(e) => set('enabled', e.target.checked)} />
            Monitor is active (uncheck to save it paused)
          </label>
          <div className="row">
            <Link className="btn" to={editing ? `/w/${ws}/monitors/${id}` : `/w/${ws}/monitors`}>
              Cancel
            </Link>
            <button className="btn primary" type="submit" disabled={busy}>
              {busy ? 'Saving…' : editing ? 'Save changes' : 'Create monitor'}
            </button>
          </div>
        </div>
      </form>
    </div>
  )
}
