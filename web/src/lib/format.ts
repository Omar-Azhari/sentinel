// Formatting helpers. The API speaks UTC; the UI renders in the workspace's
// display time zone and always labels the zone, so screenshots and pasted
// timestamps stay unambiguous.

const NONE = '—'

const cache = new Map<string, Intl.DateTimeFormat>()
function dtf(tz: string, opts: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const key = tz + JSON.stringify(opts)
  let f = cache.get(key)
  if (!f) {
    f = new Intl.DateTimeFormat('en-AU', { timeZone: tz, hourCycle: 'h23', ...opts })
    cache.set(key, f)
  }
  return f
}

function toDate(v: string | Date | null | undefined): Date | null {
  if (!v) return null
  const d = typeof v === 'string' ? new Date(v) : v
  return Number.isNaN(d.getTime()) ? null : d
}

/** tzAbbr returns the short zone name in effect at the given instant, e.g. AEDT. */
export function tzAbbr(tz: string, at: Date = new Date()): string {
  const part = dtf(tz, { timeZoneName: 'short' })
    .formatToParts(at)
    .find((p) => p.type === 'timeZoneName')
  return part?.value ?? tz
}

export function fmtTime(v: string | Date | null | undefined, tz: string, seconds = true): string {
  const d = toDate(v)
  if (!d) return NONE
  return dtf(tz, { hour: '2-digit', minute: '2-digit', ...(seconds ? { second: '2-digit' } : {}) }).format(d)
}

export function fmtDateTime(v: string | Date | null | undefined, tz: string): string {
  const d = toDate(v)
  if (!d) return NONE
  return dtf(tz, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }).format(d)
}

export function fmtDate(v: string | Date | null | undefined, tz: string): string {
  const d = toDate(v)
  if (!d) return NONE
  return dtf(tz, { day: 'numeric', month: 'short', year: 'numeric' }).format(d)
}

/** fmtFull is the unambiguous form used in tooltips and titles. */
export function fmtFull(v: string | Date | null | undefined, tz: string): string {
  const d = toDate(v)
  if (!d) return NONE
  const body = dtf(tz, {
    weekday: 'short',
    day: 'numeric',
    month: 'short',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  }).format(d)
  return `${body} ${tzAbbr(tz, d)}`
}

export function relative(v: string | Date | null | undefined, now: number = Date.now()): string {
  const d = toDate(v)
  if (!d) return 'never'
  const s = Math.round((now - d.getTime()) / 1000)
  if (s < -5) return `in ${duration(-s)}`
  if (s < 5) return 'just now'
  if (s < 60) return `${s}s ago`
  if (s < 3600) return `${Math.floor(s / 60)}m ago`
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`
  return `${Math.floor(s / 86400)}d ago`
}

/** duration renders seconds compactly: 45s, 3m 20s, 1h 04m, 2d 3h. */
export function duration(totalSeconds: number | null | undefined): string {
  if (totalSeconds === null || totalSeconds === undefined || !Number.isFinite(totalSeconds)) return NONE
  const s = Math.max(0, Math.round(totalSeconds))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ${String(m % 60).padStart(2, '0')}m`
  const d = Math.floor(h / 24)
  return `${d}d ${h % 24}h`
}

export function ms(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return NONE
  if (v >= 10000) return `${(v / 1000).toFixed(1)} s`
  return `${Math.round(v).toLocaleString('en-AU')} ms`
}

/**
 * pct formats availability. Values are never rounded up to 100: 99.996 shows
 * as 99.99, so a single failure is never hidden.
 */
export function pct(v: number | null | undefined, digits = 2): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return NONE
  const f = 10 ** digits
  const floored = Math.floor(v * f) / f
  return `${floored.toFixed(digits)}%`
}

export function int(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return NONE
  return Math.round(v).toLocaleString('en-AU')
}

export function plural(n: number, one: string, many = `${one}s`): string {
  return `${int(n)} ${n === 1 ? one : many}`
}

export function hostOf(url: string): string {
  try {
    return new URL(url).host
  } catch {
    return url
  }
}

export const regionNames: Record<string, string> = {
  syd: 'Sydney',
  sin: 'Singapore',
  mel: 'Melbourne',
  per: 'Perth',
}

export function regionLabel(r: string): string {
  return regionNames[r] ?? r
}

export const errorCategoryLabels: Record<string, string> = {
  http_status: 'Unexpected status',
  timeout: 'Timeout',
  connection: 'Connection failed',
  dns: 'DNS failure',
  tls: 'TLS error',
  blocked: 'Blocked by egress policy',
  redirect: 'Redirect problem',
  body_too_large: 'Response too large',
  internal: 'Checker error',
}

export function errorLabel(cat: string | null | undefined): string {
  if (!cat) return NONE
  return errorCategoryLabels[cat] ?? cat.replace(/_/g, ' ')
}
