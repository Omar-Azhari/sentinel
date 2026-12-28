import { useEffect, useId, useRef, useState, type ButtonHTMLAttributes, type ReactNode } from 'react'
import { AlertTriangle, CircleAlert, Info, RotateCw, WifiOff } from 'lucide-react'
import { ApiError } from '../api/client'
import { errorText } from '../lib/toast'
import { fmtDateTime, fmtFull, fmtTime, relative } from '../lib/format'
import { useNow, useWorkspace } from '../lib/workspace'

export function Panel({
  title,
  meta,
  tools,
  children,
  flush,
  id,
  className,
}: {
  title?: ReactNode
  meta?: ReactNode
  tools?: ReactNode
  children: ReactNode
  flush?: boolean
  id?: string
  className?: string
}) {
  const hid = useId()
  return (
    <section className={`panel ${className ?? ''}`} aria-labelledby={title ? hid : undefined} id={id}>
      {(title || tools) && (
        <div className="panel-head">
          {title && <h2 id={hid}>{title}</h2>}
          {meta && <span className="meta">{meta}</span>}
          {tools && <div className="tools">{tools}</div>}
        </div>
      )}
      <div className={`panel-body ${flush ? 'flush' : ''}`}>{children}</div>
    </section>
  )
}

export function Banner({
  tone,
  title,
  children,
  actions,
}: {
  tone: 'warning' | 'danger' | 'info'
  title: ReactNode
  children?: ReactNode
  actions?: ReactNode
}) {
  const Icon = tone === 'info' ? Info : tone === 'danger' ? CircleAlert : AlertTriangle
  return (
    <div className={`banner ${tone}`} role={tone === 'danger' ? 'alert' : 'status'}>
      <Icon size={16} aria-hidden />
      <div>
        <strong>{title}</strong>
        {children && <div className="muted">{children}</div>}
      </div>
      {actions && <div className="actions">{actions}</div>}
    </div>
  )
}

export function Empty({
  title,
  children,
  actions,
  center,
}: {
  title: string
  children?: ReactNode
  actions?: ReactNode
  center?: boolean
}) {
  return (
    <div className={`empty ${center ? 'center' : ''}`}>
      <h3>{title}</h3>
      {children && <div>{children}</div>}
      {actions && <div className="actions">{actions}</div>}
    </div>
  )
}

/** ErrorState explains a failed load and offers a retry. */
export function ErrorState({ error, onRetry, compact }: { error: unknown; onRetry?: () => void; compact?: boolean }) {
  const offline = error instanceof ApiError && error.code === 'network'
  const { text, detail } = errorText(error, 'This section could not be loaded.')
  return (
    <div className={compact ? 'empty' : 'empty'} role="alert">
      <h3 className="row">
        {offline ? <WifiOff size={16} aria-hidden /> : <CircleAlert size={16} color="var(--destructive)" aria-hidden />}
        {offline ? 'Cannot reach Sentinel' : 'Could not load this section'}
      </h3>
      <div>{text}</div>
      {detail && (
        <div className="faint mono" style={{ fontSize: 12 }}>
          {detail}
        </div>
      )}
      {onRetry && (
        <div className="actions">
          <button className="btn sm" onClick={onRetry}>
            <RotateCw size={14} aria-hidden /> Retry
          </button>
        </div>
      )}
    </div>
  )
}

export function SkeletonRows({ rows = 6, label = 'Loading' }: { rows?: number; label?: string }) {
  return (
    <div role="status" aria-label={label} style={{ padding: '4px 16px' }}>
      {Array.from({ length: rows }).map((_, i) => (
        <div key={i} className="skeleton skeleton-line" style={{ width: `${92 - ((i * 13) % 35)}%` }} />
      ))}
      <span className="visually-hidden">{label}…</span>
    </div>
  )
}

export function SkeletonBlock({ height = 160, label = 'Loading' }: { height?: number; label?: string }) {
  return (
    <div role="status" aria-label={label} className="skeleton" style={{ height, width: '100%' }}>
      <span className="visually-hidden">{label}…</span>
    </div>
  )
}

/** Time renders a workspace-local time with the full timestamp on hover. */
export function Time({
  value,
  mode = 'relative',
}: {
  value: string | null | undefined
  mode?: 'relative' | 'time' | 'datetime'
}) {
  const { tz } = useWorkspace()
  const now = useNow(10_000)
  if (!value) return <span className="faint">—</span>
  const full = fmtFull(value, tz)
  const text =
    mode === 'relative' ? relative(value, now) : mode === 'time' ? fmtTime(value, tz) : fmtDateTime(value, tz)
  return (
    <time dateTime={value} title={full} className="num">
      {text}
    </time>
  )
}

/**
 * ActionButton is a button that, when disabled for a reason (role, state),
 * says why, both on hover and to assistive technology.
 */
export function ActionButton({
  reason,
  children,
  className = 'btn',
  ...rest
}: ButtonHTMLAttributes<HTMLButtonElement> & { reason?: string }) {
  const id = useId()
  if (reason) {
    return (
      <span title={reason} style={{ display: 'inline-flex' }}>
        <button
          {...rest}
          className={className}
          aria-disabled="true"
          aria-describedby={id}
          onClick={(e) => e.preventDefault()}
        >
          {children}
        </button>
        <span id={id} className="visually-hidden">
          {reason}
        </span>
      </span>
    )
  }
  return (
    <button {...rest} className={className}>
      {children}
    </button>
  )
}

/** ConfirmDialog is a modal confirmation for destructive or public actions. */
export function ConfirmDialog({
  open,
  title,
  children,
  confirmLabel,
  tone = 'primary',
  busy,
  onConfirm,
  onCancel,
  requireText,
}: {
  open: boolean
  title: string
  children: ReactNode
  confirmLabel: string
  tone?: 'primary' | 'danger'
  busy?: boolean
  onConfirm: () => void
  onCancel: () => void
  requireText?: string
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const [typed, setTyped] = useState('')
  const hid = useId()
  useEffect(() => {
    const d = ref.current
    if (!d) return
    if (open && !d.open) {
      setTyped('')
      d.showModal()
    } else if (!open && d.open) d.close()
  }, [open])
  const blocked = !!requireText && typed.trim() !== requireText
  return (
    <dialog ref={ref} className="modal" aria-labelledby={hid} onCancel={(e) => (e.preventDefault(), onCancel())}>
      <form
        method="dialog"
        onSubmit={(e) => {
          e.preventDefault()
          if (!blocked && !busy) onConfirm()
        }}
      >
        <div className="modal-body">
          <h2 id={hid}>{title}</h2>
          <div className="muted" style={{ fontSize: 13 }}>
            {children}
          </div>
          {requireText && (
            <div className="field">
              <label htmlFor={`${hid}-c`}>
                Type <code>{requireText}</code> to confirm
              </label>
              <input
                id={`${hid}-c`}
                className="input"
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                autoComplete="off"
              />
            </div>
          )}
        </div>
        <div className="modal-foot">
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button
            type="submit"
            className={`btn ${tone === 'danger' ? 'danger' : 'primary'}`}
            disabled={blocked || busy}
            autoFocus={!requireText}
          >
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </form>
    </dialog>
  )
}

export function Segmented<T extends string>({
  value,
  options,
  onChange,
  label,
}: {
  value: T
  options: { value: T; label: string; title?: string }[]
  onChange: (v: T) => void
  label: string
}) {
  return (
    <div className="segmented" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          role="radio"
          aria-checked={o.value === value}
          title={o.title}
          tabIndex={o.value === value ? 0 : -1}
          onClick={() => onChange(o.value)}
          onKeyDown={(e) => {
            const i = options.findIndex((x) => x.value === value)
            if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
              e.preventDefault()
              onChange(options[(i + 1) % options.length].value)
            } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
              e.preventDefault()
              onChange(options[(i - 1 + options.length) % options.length].value)
            }
          }}
        >
          {o.label}
        </button>
      ))}
    </div>
  )
}

export function Tabs<T extends string>({
  value,
  tabs,
  onChange,
  label,
  idPrefix,
}: {
  value: T
  tabs: { value: T; label: string }[]
  onChange: (v: T) => void
  label: string
  idPrefix: string
}) {
  return (
    <div className="tabs" role="tablist" aria-label={label}>
      {tabs.map((t, i) => (
        <button
          key={t.value}
          role="tab"
          id={`${idPrefix}-tab-${t.value}`}
          aria-controls={`${idPrefix}-panel-${t.value}`}
          aria-selected={t.value === value}
          tabIndex={t.value === value ? 0 : -1}
          onClick={() => onChange(t.value)}
          onKeyDown={(e) => {
            if (e.key === 'ArrowRight') onChange(tabs[(i + 1) % tabs.length].value)
            if (e.key === 'ArrowLeft') onChange(tabs[(i - 1 + tabs.length) % tabs.length].value)
          }}
        >
          {t.label}
        </button>
      ))}
    </div>
  )
}

export function Field({
  label,
  hint,
  error,
  children,
  htmlFor,
  className,
}: {
  label: ReactNode
  hint?: ReactNode
  error?: string
  children: ReactNode
  htmlFor: string
  className?: string
}) {
  return (
    <div className={`field ${className ?? ''}`}>
      <label htmlFor={htmlFor}>{label}</label>
      {children}
      {error ? (
        <div className="error" id={`${htmlFor}-error`} role="alert">
          <CircleAlert size={12} aria-hidden /> {error}
        </div>
      ) : (
        hint && (
          <div className="hint" id={`${htmlFor}-hint`}>
            {hint}
          </div>
        )
      )}
    </div>
  )
}

export function Pagination({
  page,
  pageSize,
  total,
  onPage,
  noun,
}: {
  page: number
  pageSize: number
  total: number
  onPage: (p: number) => void
  noun: string
}) {
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const from = total === 0 ? 0 : (page - 1) * pageSize + 1
  const to = Math.min(total, page * pageSize)
  return (
    <nav className="table-foot" aria-label="Pagination">
      <span className="num">
        {from}–{to} of {total} {noun}
      </span>
      <div className="row">
        <button className="btn sm" disabled={page <= 1} onClick={() => onPage(page - 1)}>
          Previous
        </button>
        <span className="num" aria-current="page">
          Page {page} of {pages}
        </span>
        <button className="btn sm" disabled={page >= pages} onClick={() => onPage(page + 1)}>
          Next
        </button>
      </div>
    </nav>
  )
}
