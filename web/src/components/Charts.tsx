import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type MouseEvent } from 'react'
import type { IncidentBand, SeriesPoint } from '../api/types'
import { fmtDateTime, fmtTime, int, ms, pct, tzAbbr } from '../lib/format'

function useWidth<T extends HTMLElement>(): [React.RefObject<T | null>, number] {
  const ref = useRef<T>(null)
  const [w, setW] = useState(0)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const ro = new ResizeObserver((entries) => setW(Math.floor(entries[0].contentRect.width)))
    ro.observe(el)
    setW(Math.floor(el.getBoundingClientRect().width))
    return () => ro.disconnect()
  }, [])
  return [ref, w]
}

/** niceMax rounds an axis maximum up to 1, 2 or 5 times a power of ten. */
export function niceTicks(max: number, count = 4): number[] {
  if (!(max > 0)) return [0, 50, 100]
  const raw = max / count
  const mag = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw) ?? raw
  const top = Math.ceil(max / step) * step
  const out: number[] = []
  for (let v = 0; v <= top + 1e-9; v += step) out.push(Math.round(v * 1000) / 1000)
  return out
}

function fmtTick(v: number): string {
  if (v >= 10000) return `${Math.round(v / 1000)}s`
  if (v >= 1000) return `${(v / 1000).toFixed(v % 1000 === 0 ? 0 : 1)}s`
  return `${v}`
}

type Props = {
  series: SeriesPoint[]
  bands: IncidentBand[]
  from: string
  to: string
  bucketSeconds: number
  tz: string
  height?: number
  threshold?: { value: number; label: string }
  title: string
}

/**
 * LatencyChart: p95 (primary) and p50 (context) latency per bucket, incident
 * bands behind the lines and a failure strip under the plot. Hover or use
 * the arrow keys for exact values; "Table" shows every bucket as rows.
 */
export function LatencyChart({ series, bands, from, to, bucketSeconds, tz, height = 200, threshold, title }: Props) {
  const [wrapRef, width] = useWidth<HTMLDivElement>()
  const [hover, setHover] = useState<number | null>(null)
  const [table, setTable] = useState(false)
  const descId = useId()

  const m = { top: 14, right: 16, bottom: 40, left: 54 }
  const plotH = height - m.top - m.bottom
  const plotW = Math.max(0, width - m.left - m.right)
  const t0 = Date.parse(from)
  const t1 = Date.parse(to)
  const span = Math.max(1, t1 - t0)
  const x = (t: number) => m.left + ((t - t0) / span) * plotW
  const bw = (bucketSeconds * 1000 * plotW) / span

  const maxY = useMemo(() => {
    let mx = 0
    for (const p of series) mx = Math.max(mx, p.p95_ms ?? 0, p.p50_ms ?? 0)
    if (threshold && threshold.value < mx * 1.6) mx = Math.max(mx, threshold.value)
    return mx * 1.08
  }, [series, threshold])
  const ticks = niceTicks(maxY)
  const top = ticks[ticks.length - 1] || 1
  const y = (v: number) => m.top + plotH - (v / top) * plotH

  const path = (key: 'p95_ms' | 'p50_ms') => {
    let d = ''
    let pen = false
    for (const p of series) {
      const v = p[key]
      if (v === null || v === undefined) {
        pen = false
        continue
      }
      const px = x(Date.parse(p.start)) + bw / 2
      d += `${pen ? 'L' : 'M'}${px.toFixed(1)},${y(v).toFixed(1)}`
      pen = true
    }
    return d
  }

  const xTicks = useMemo(() => {
    const n = width < 500 ? 3 : 6
    return Array.from({ length: n + 1 }, (_, i) => t0 + (span * i) / n)
  }, [t0, span, width])

  const totalChecks = series.reduce((a, p) => a + p.checks, 0)
  const totalDown = series.reduce((a, p) => a + p.down, 0)
  const hp = hover !== null ? series[hover] : null
  const bandAt = (t: number) =>
    bands.find(
      (b) =>
        Date.parse(b.opened_at) <= t + bucketSeconds * 1000 && (b.resolved_at ? Date.parse(b.resolved_at) : t1) >= t,
    )

  const pick = (e: MouseEvent<SVGRectElement>) => {
    const r = (e.currentTarget as SVGRectElement).getBoundingClientRect()
    const t = t0 + ((e.clientX - r.left) / r.width) * span
    let best = 0
    let bd = Infinity
    series.forEach((p, i) => {
      const d = Math.abs(Date.parse(p.start) + (bucketSeconds * 1000) / 2 - t)
      if (d < bd) {
        bd = d
        best = i
      }
    })
    setHover(best)
  }
  const onKey = (e: KeyboardEvent) => {
    if (!series.length) return
    if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
      e.preventDefault()
      const dir = e.key === 'ArrowRight' ? 1 : -1
      setHover((h) => Math.min(series.length - 1, Math.max(0, (h ?? (dir > 0 ? -1 : series.length)) + dir)))
    } else if (e.key === 'Home') setHover(0)
    else if (e.key === 'End') setHover(series.length - 1)
    else if (e.key === 'Escape') setHover(null)
  }
  const describe = (p: SeriesPoint) => {
    const s = Date.parse(p.start)
    const band = bandAt(s)
    return [
      `${fmtDateTime(p.start, tz)} to ${fmtTime(new Date(s + bucketSeconds * 1000), tz, false)}`,
      p.checks ? `p95 ${ms(p.p95_ms)}, p50 ${ms(p.p50_ms)}` : 'no checks',
      `${p.checks} checks, ${p.down} failed, ${p.degraded} degraded`,
      band ? `during INC-${band.number}` : '',
    ]
      .filter(Boolean)
      .join('; ')
  }

  const tipLeft = hp ? Math.min(Math.max(x(Date.parse(hp.start)) + bw / 2 + 12, 0), Math.max(0, width - 190)) : 0

  return (
    <div className="chart">
      <div
        ref={wrapRef}
        tabIndex={0}
        role="group"
        aria-roledescription="chart"
        aria-label={`${title}. ${int(totalChecks)} checks, ${int(totalDown)} failed, ${bands.length} incidents in range.`}
        aria-describedby={descId}
        onKeyDown={onKey}
        onBlur={() => setHover(null)}
        style={{ position: 'relative', borderRadius: 4 }}
      >
        <span id={descId} className="visually-hidden">
          Use the left and right arrow keys to read each time bucket. Times in {tzAbbr(tz)}.
        </span>
        {width > 0 && (
          <svg width={width} height={height} aria-hidden="true">
            <g className="grid">
              {ticks.map((t) => (
                <line key={t} x1={m.left} x2={m.left + plotW} y1={y(t)} y2={y(t)} strokeWidth={1} />
              ))}
            </g>
            {bands.map((b) => {
              const bx0 = Math.max(m.left, x(Date.parse(b.opened_at)))
              const bx1 = Math.min(m.left + plotW, x(b.resolved_at ? Date.parse(b.resolved_at) : t1))
              if (bx1 <= bx0 - 1) return null
              const w = Math.max(2, bx1 - bx0)
              return (
                <g key={b.id}>
                  <rect x={bx0} y={m.top} width={w} height={plotH} fill="var(--chart-band)" />
                  <line
                    x1={bx0}
                    x2={bx0}
                    y1={m.top}
                    y2={m.top + plotH}
                    stroke="var(--chart-band-edge)"
                    strokeWidth={1}
                  />
                  {w > 58 && (
                    <text x={bx0 + 6} y={m.top + 12} fontSize={11} fill="var(--text-muted)">
                      INC-{b.number}
                    </text>
                  )}
                </g>
              )
            })}
            {threshold && threshold.value <= top && (
              <g>
                <line
                  x1={m.left}
                  x2={m.left + plotW}
                  y1={y(threshold.value)}
                  y2={y(threshold.value)}
                  stroke="var(--text-muted)"
                  strokeWidth={1.5}
                  strokeDasharray="6 4"
                />
                <text
                  x={m.left + plotW - 4}
                  y={y(threshold.value) - 5}
                  fontSize={11}
                  textAnchor="end"
                  fill="var(--text-muted)"
                >
                  {threshold.label} {ms(threshold.value)}
                </text>
              </g>
            )}
            <path
              d={path('p50_ms')}
              fill="none"
              stroke="var(--chart-context)"
              strokeWidth={1.5}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
            <path
              d={path('p95_ms')}
              fill="none"
              stroke="var(--chart-line)"
              strokeWidth={2}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
            {/* failure strip */}
            <g>
              {series.map((p) => {
                const px = x(Date.parse(p.start))
                const cls =
                  p.checks === 0
                    ? 'var(--surface-3)'
                    : p.down > 0
                      ? 'var(--destructive)'
                      : p.degraded > 0
                        ? 'var(--warning)'
                        : 'var(--surface-2)'
                return (
                  <rect
                    key={p.start}
                    x={px + 0.5}
                    y={m.top + plotH + 6}
                    width={Math.max(1, bw - 1)}
                    height={6}
                    fill={cls}
                  />
                )
              })}
            </g>
            <g className="axis">
              {ticks.map((t, i) => (
                <text key={t} x={m.left - 8} y={y(t) + 4} textAnchor="end">
                  {fmtTick(t)}
                  {i === ticks.length - 1 ? ' ms' : ''}
                </text>
              ))}
              {xTicks.map((t, i) => (
                <text
                  key={t}
                  x={x(t)}
                  y={height - 8}
                  textAnchor={i === 0 ? 'start' : i === xTicks.length - 1 ? 'end' : 'middle'}
                >
                  {span > 2 * 86400_000 ? fmtDateTime(new Date(t), tz) : fmtTime(new Date(t), tz, false)}
                </text>
              ))}
            </g>
            {hp && (
              <g>
                <line
                  x1={x(Date.parse(hp.start)) + bw / 2}
                  x2={x(Date.parse(hp.start)) + bw / 2}
                  y1={m.top}
                  y2={m.top + plotH + 12}
                  stroke="var(--border-strong)"
                  strokeWidth={1}
                />
                {hp.p95_ms !== null && (
                  <circle
                    cx={x(Date.parse(hp.start)) + bw / 2}
                    cy={y(hp.p95_ms)}
                    r={4}
                    fill="var(--chart-line)"
                    stroke="var(--surface-1)"
                    strokeWidth={2}
                  />
                )}
                {hp.p50_ms !== null && (
                  <circle
                    cx={x(Date.parse(hp.start)) + bw / 2}
                    cy={y(hp.p50_ms)}
                    r={4}
                    fill="var(--chart-context)"
                    stroke="var(--surface-1)"
                    strokeWidth={2}
                  />
                )}
              </g>
            )}
            <rect
              x={m.left}
              y={m.top}
              width={plotW}
              height={plotH + 14}
              fill="transparent"
              onMouseMove={pick}
              onMouseLeave={() => setHover(null)}
            />
          </svg>
        )}
        {hp && (
          <div className="chart-tooltip" style={{ left: tipLeft, top: m.top }}>
            <div className="t">
              {fmtDateTime(hp.start, tz)} – {fmtTime(new Date(Date.parse(hp.start) + bucketSeconds * 1000), tz, false)}
            </div>
            {hp.checks === 0 ? (
              <div>No checks in this bucket</div>
            ) : (
              <>
                <div className="r">
                  <span>p95</span>
                  <span>{ms(hp.p95_ms)}</span>
                </div>
                <div className="r">
                  <span>p50</span>
                  <span>{ms(hp.p50_ms)}</span>
                </div>
                <div className="r">
                  <span>Checks</span>
                  <span>{int(hp.checks)}</span>
                </div>
                <div className="r">
                  <span>Failed</span>
                  <span>{int(hp.down)}</span>
                </div>
                {hp.degraded > 0 && (
                  <div className="r">
                    <span>Degraded</span>
                    <span>{int(hp.degraded)}</span>
                  </div>
                )}
                <div className="r">
                  <span>Available</span>
                  <span>{pct(((hp.checks - hp.down) / hp.checks) * 100)}</span>
                </div>
              </>
            )}
            {(() => {
              const b = bandAt(Date.parse(hp.start))
              return b ? <div style={{ marginTop: 2 }}>During INC-{b.number}</div> : null
            })()}
          </div>
        )}
        <div aria-live="polite" className="visually-hidden">
          {hp ? describe(hp) : ''}
        </div>
      </div>
      <div className="row between wrap" style={{ marginTop: 8 }}>
        <div className="legend">
          <span className="key">
            <span className="swatch" aria-hidden /> p95 latency
          </span>
          <span className="key">
            <span className="swatch p50" aria-hidden /> p50 latency
          </span>
          <span className="key">
            <span className="swatch band" aria-hidden /> Incident open
          </span>
          <span className="key">
            <span className="swatch fail" aria-hidden /> Bucket with failed checks
          </span>
        </div>
        <button className="btn ghost sm" onClick={() => setTable((t) => !t)} aria-expanded={table}>
          {table ? 'Hide table' : 'View as table'}
        </button>
      </div>
      {table && (
        <div
          className="table-wrap"
          style={{ maxHeight: 280, marginTop: 8, border: '1px solid var(--border)', borderRadius: 5 }}
        >
          <table className="data">
            <caption className="visually-hidden">{title}, one row per bucket</caption>
            <thead>
              <tr>
                <th scope="col">Bucket start ({tzAbbr(tz)})</th>
                <th scope="col" className="num">
                  Checks
                </th>
                <th scope="col" className="num">
                  Failed
                </th>
                <th scope="col" className="num">
                  Degraded
                </th>
                <th scope="col" className="num">
                  p50
                </th>
                <th scope="col" className="num">
                  p95
                </th>
              </tr>
            </thead>
            <tbody>
              {series
                .filter((p) => p.checks > 0)
                .map((p) => (
                  <tr key={p.start}>
                    <td>{fmtDateTime(p.start, tz)}</td>
                    <td className="num">{int(p.checks)}</td>
                    <td className="num">{int(p.down)}</td>
                    <td className="num">{int(p.degraded)}</td>
                    <td className="num">{ms(p.p50_ms)}</td>
                    <td className="num">{ms(p.p95_ms)}</td>
                  </tr>
                ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

type Spark = { start: string; p95_ms: number | null; checks: number; down: number; degraded: number }

/** Sparkline: 24h p95 trend with failure ticks underneath. */
export function Sparkline({ cells, width = 120, height = 26 }: { cells: Spark[]; width?: number; height?: number }) {
  const vals = cells.map((c) => c.p95_ms).filter((v): v is number => v !== null)
  const failed = cells.filter((c) => c.down > 0).length
  if (!cells.length || !vals.length) {
    return (
      <span className="faint" style={{ fontSize: 12 }}>
        No data
      </span>
    )
  }
  const max = Math.max(...vals)
  const min = Math.min(...vals)
  const lineH = height - 6
  const step = width / cells.length
  let d = ''
  let pen = false
  cells.forEach((c, i) => {
    if (c.p95_ms === null) {
      pen = false
      return
    }
    const py = 1 + lineH - 2 - ((c.p95_ms - min) / Math.max(1, max - min)) * (lineH - 3)
    d += `${pen ? 'L' : 'M'}${(i * step + step / 2).toFixed(1)},${py.toFixed(1)}`
    pen = true
  })
  const label = `p95 over 24 hours from ${ms(min)} to ${ms(max)}; ${failed} of ${cells.length} hours had failed checks`
  return (
    <svg className="sparkline" width={width} height={height} role="img" aria-label={label}>
      <title>{label}</title>
      <path
        d={d}
        fill="none"
        stroke="var(--chart-line)"
        strokeWidth={1.5}
        strokeLinejoin="round"
        strokeLinecap="round"
      />
      {cells.map((c, i) =>
        c.down > 0 || c.degraded > 0 ? (
          <rect
            key={c.start}
            x={i * step + 0.5}
            y={height - 4}
            width={Math.max(1, step - 1)}
            height={4}
            fill={c.down > 0 ? 'var(--destructive)' : 'var(--warning)'}
          />
        ) : null,
      )}
    </svg>
  )
}

type Cell = { start: string; checks: number; down: number; degraded: number }

/** MatrixStrip: one cell per time bucket for a service row. */
export function MatrixStrip({ cells, tz, bucketLabel }: { cells: Cell[]; tz: string; bucketLabel: string }) {
  const failed = cells.filter((c) => c.down > 0).length
  return (
    <div
      className="matrix-cells"
      style={{ gridTemplateColumns: `repeat(${cells.length}, minmax(0, 1fr))` }}
      role="img"
      aria-label={`${failed} of ${cells.length} ${bucketLabel} buckets had failed checks`}
    >
      {cells.map((c) => {
        const cls = c.checks === 0 ? 'nodata' : c.down > 0 ? 'down' : c.degraded > 0 ? 'degraded' : ''
        const title = `${fmtDateTime(c.start, tz)} · ${c.checks ? `${c.checks} checks, ${c.down} failed, ${c.degraded} degraded` : 'no checks'}`
        return <span key={c.start} className={`cell ${cls}`} title={title} />
      })}
    </div>
  )
}

/** Waterfall shows the phases of one HTTP check on a shared time axis. */
export function Waterfall({
  timing,
}: {
  timing: {
    dns_ms?: number
    connect_ms?: number
    tls_ms?: number
    wait_ms?: number
    transfer_ms?: number
    total_ms?: number
  }
}) {
  const phases = [
    { key: 'dns', label: 'DNS', v: timing.dns_ms ?? 0 },
    { key: 'connect', label: 'Connect', v: timing.connect_ms ?? 0 },
    { key: 'tls', label: 'TLS', v: timing.tls_ms ?? 0 },
    { key: 'wait', label: 'Server wait', v: timing.wait_ms ?? 0 },
    { key: 'transfer', label: 'Transfer', v: timing.transfer_ms ?? 0 },
  ]
  const total = Math.max(
    timing.total_ms ?? 0,
    phases.reduce((a, p) => a + p.v, 0),
    1,
  )
  let offset = 0
  return (
    <div className="waterfall" role="table" aria-label="Request timing phases">
      {phases.map((p) => {
        const left = (offset / total) * 100
        const w = (p.v / total) * 100
        offset += p.v
        return (
          <div className="wf-row" role="row" key={p.key}>
            <span role="rowheader" className="muted">
              {p.label}
            </span>
            <span className="track" role="cell" aria-label={`${p.label} starts at ${ms(offset - p.v)}`}>
              {p.v > 0 && (
                <span className={`bar wf-${p.key}`} style={{ left: `${left}%`, width: `${Math.max(w, 0.6)}%` }} />
              )}
            </span>
            <span role="cell" className="num" style={{ textAlign: 'right' }}>
              {p.v > 0 ? ms(p.v) : p.key === 'tls' ? 'n/a' : ms(p.v)}
            </span>
          </div>
        )
      })}
      <div className="wf-row" role="row" style={{ borderTop: '1px solid var(--border)', paddingTop: 6 }}>
        <span role="rowheader">Total</span>
        <span role="cell" />
        <span role="cell" className="num" style={{ textAlign: 'right', fontWeight: 600 }}>
          {ms(timing.total_ms ?? total)}
        </span>
      </div>
    </div>
  )
}
