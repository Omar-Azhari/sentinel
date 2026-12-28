import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { Pencil } from 'lucide-react'
import { useChecks, useMonitor, useMonitorStats, type CheckQuery } from '../api/hooks'
import type { CheckResult, MonitorStats, Summary } from '../api/types'
import { LatencyChart, Waterfall } from '../components/Charts'
import { DeleteMonitorButton, PauseResumeButton, RegionStates, RunNowButton } from '../components/MonitorActions'
import { usePageTitle } from '../components/Shell'
import { StatusBadge } from '../components/Status'
import { ActionButton, Banner, Empty, ErrorState, Panel, SkeletonBlock, SkeletonRows, Time } from '../components/ui'
import { errorLabel, int, ms, pct, regionLabel } from '../lib/format'
import { needs } from '../lib/session'
import { periodLabels, usePeriod, useReportFreshness, useWorkspace } from '../lib/workspace'
import { NotFound } from './NotFound'
import { ApiError } from '../api/client'

export function MonitorDetailPage() {
  const { id } = useParams()
  const { ws, tz, role } = useWorkspace()
  const [period] = usePeriod()
  const nav = useNavigate()
  const d = useMonitor(id)
  const stats = useMonitorStats(id, period)
  const m = d.data?.monitor
  usePageTitle(m?.name ?? 'Monitor', [{ label: 'Monitors', to: `/w/${ws}/monitors` }])
  useReportFreshness(stats.dataUpdatedAt, true)

  if (d.error instanceof ApiError && d.error.status === 404)
    return <NotFound message="This monitor does not exist or was deleted." />
  if (d.isError && !d.data)
    return (
      <div className="page">
        <Panel>
          <ErrorState error={d.error} onRetry={() => void d.refetch()} />
        </Panel>
      </div>
    )
  if (!d.data || !m)
    return (
      <div className="page">
        <SkeletonBlock height={80} />
        <SkeletonBlock height={260} />
      </div>
    )

  const s = stats.data
  return (
    <div className="page">
      <div className="page-head">
        <div className="stack" style={{ gap: 6, minWidth: 0 }}>
          <div className="row wrap" style={{ gap: 12 }}>
            <StatusBadge status={d.data.status} />
            <span className="muted" style={{ fontSize: 13 }}>
              since <Time value={d.data.state.status_changed_at} mode="datetime" />
            </span>
            {d.data.state.open_incident_id && (
              <Link className="pill danger" to={`/w/${ws}/incidents/${d.data.state.open_incident_id}`}>
                Incident open
              </Link>
            )}
          </div>
          <div className="mono muted" style={{ fontSize: 13, overflowWrap: 'anywhere' }}>
            {m.method} {m.target_url}
          </div>
        </div>
        <div className="row wrap">
          <RunNowButton monitor={m} />
          <ActionButton
            className="btn"
            reason={needs(role, 'engineer')}
            onClick={() => nav(`/w/${ws}/monitors/${m.id}/edit`)}
          >
            <Pencil size={14} aria-hidden /> Edit
          </ActionButton>
          <PauseResumeButton monitor={m} />
          <DeleteMonitorButton monitor={m} />
        </div>
      </div>

      {!m.enabled && (
        <Banner tone="info" title="This monitor is paused">
          No checks run while paused
          {m.paused_at ? (
            <>
              {' '}
              (paused <Time value={m.paused_at} />)
            </>
          ) : null}
          . Paused time is excluded from availability and SLO figures rather than counted as up or down.
        </Banner>
      )}
      {s?.no_data_reason && <NoDataBanner reason={s.no_data_reason} />}

      <StatsCompare s={s} />

      <div className="grid main-side">
        <Panel title="Latency" meta={`${periodLabels[period]} · scheduled checks only`}>
          {!s ? (
            <SkeletonBlock height={220} label="Loading latency" />
          ) : s.summary.checks === 0 ? (
            <Empty title="No checks in this window">{explainNoData(s, m.enabled)}</Empty>
          ) : (
            <LatencyChart
              title={`${m.name} latency, ${periodLabels[period].toLowerCase()}`}
              series={s.series}
              bands={s.incidents}
              from={s.window.from}
              to={s.window.to}
              bucketSeconds={s.window.bucket_seconds}
              tz={tz}
              height={220}
              threshold={{ value: m.degraded_threshold_ms, label: 'Degraded above' }}
            />
          )}
        </Panel>
        <div className="stack">
          <Panel title="Regions" meta="Current state" flush>
            <RegionStates regions={d.data.regions} />
            <p className="faint" style={{ fontSize: 12, padding: '8px 16px 12px' }}>
              Regions are worker labels. In local development every region runs on the same machine, so they share a
              network path.
            </p>
          </Panel>
          <Panel title="By region" meta={periodLabels[period]} flush>
            {!s ? (
              <SkeletonRows rows={2} />
            ) : s.regions.length === 0 ? (
              <Empty title="No regional data" />
            ) : (
              <table className="data">
                <thead>
                  <tr>
                    <th scope="col">Region</th>
                    <th scope="col" className="num">
                      Checks
                    </th>
                    <th scope="col" className="num">
                      Available
                    </th>
                    <th scope="col" className="num">
                      p95
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {s.regions.map((r) => (
                    <tr key={r.region}>
                      <td>{regionLabel(r.region)}</td>
                      <td className="num">{int(r.checks)}</td>
                      <td className="num">{pct(r.availability, 2)}</td>
                      <td className="num">{ms(r.p95_ms)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </Panel>
        </div>
      </div>
      <CheckResults monitorId={m.id} regions={m.regions} />
    </div>
  )
}

function explainNoData(s: MonitorStats, enabled: boolean): string {
  if (s.no_data_reason) return reasonText[s.no_data_reason] ?? s.no_data_reason
  if (!enabled) return 'The monitor was paused for this whole window.'
  return 'No scheduled check finished in this window. If this persists, the worker may be down: see Settings → System.'
}

const reasonText: Record<string, string> = {
  paused:
    'The monitor was paused for this whole window, so there is nothing to show. Paused time is not counted as downtime.',
  created_during_window:
    'The monitor was created during this window; figures cover only the time since it was created.',
}

function NoDataBanner({ reason }: { reason: string }) {
  return (
    <Banner tone="info" title="Partial data">
      {reasonText[reason] ?? reason}
    </Banner>
  )
}

function delta(cur: number | null, prev: number | null, unit: 'ms' | 'pp') {
  if (cur === null || prev === null) return null
  const diff = cur - prev
  if (Math.abs(diff) < (unit === 'ms' ? 1 : 0.001)) return <span>no change</span>
  const worse = unit === 'ms' ? diff > 0 : diff < 0
  const text =
    unit === 'ms'
      ? `${diff > 0 ? '+' : '−'}${ms(Math.abs(diff))}`
      : `${diff > 0 ? '+' : '−'}${Math.abs(diff).toFixed(3)} pp`
  return (
    <span
      className={worse ? 'up' : 'down'}
      title={worse ? 'Worse than the previous window' : 'Better than the previous window'}
    >
      {text} {worse ? '(worse)' : '(better)'}
    </span>
  )
}

function StatsCompare({ s }: { s: MonitorStats | undefined }) {
  if (!s)
    return (
      <div className="stats">
        {Array.from({ length: 5 }).map((_, i) => (
          <div className="stat" key={i}>
            <div className="skeleton" style={{ height: 12, width: 80 }} />
            <div className="skeleton" style={{ height: 22, width: 64, marginTop: 6 }} />
          </div>
        ))}
      </div>
    )
  const c: Summary = s.summary
  const p: Summary = s.previous
  const coverage =
    c.synthetic_checks === 0 && s.expected_checks > 0 ? Math.min(100, (c.checks / s.expected_checks) * 100) : null
  return (
    <div className="stats" role="list" aria-label="Window figures compared with the previous window">
      <div className="stat" role="listitem">
        <span className="label">Availability</span>
        <span className="value">{pct(c.availability, 3)}</span>
        <span className="sub">{delta(c.availability, p.availability, 'pp') ?? 'no previous data'}</span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">p50</span>
        <span className="value">{ms(c.p50_ms)}</span>
        <span className="sub">{delta(c.p50_ms, p.p50_ms, 'ms') ?? 'no previous data'}</span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">p95</span>
        <span className="value">{ms(c.p95_ms)}</span>
        <span className="sub">{delta(c.p95_ms, p.p95_ms, 'ms') ?? 'no previous data'}</span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">p99</span>
        <span className="value">{ms(c.p99_ms)}</span>
        <span className="sub">from {int(c.latency_samples)} timed responses</span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">Checks</span>
        <span className="value">{int(c.checks)}</span>
        <span className="sub">
          {int(c.down)} failed · {int(c.degraded)} degraded
          {coverage !== null && ` · ${Math.floor(coverage)}% of scheduled`}
          {c.synthetic_checks > 0 && ` · ${int(c.synthetic_checks)} synthetic`}
        </span>
      </div>
    </div>
  )
}

function CheckResults({ monitorId, regions }: { monitorId: string; regions: string[] }) {
  const { tz } = useWorkspace()
  const [filters, setFilters] = useState<CheckQuery>({ limit: 50 })
  const [cursors, setCursors] = useState<string[]>([])
  const [selected, setSelected] = useState<CheckResult | null>(null)
  const checks = useChecks(monitorId, filters)
  const set = (f: Partial<CheckQuery>) => {
    setCursors([])
    setFilters((x) => ({ ...x, ...f, before: undefined }))
  }
  return (
    <div className="grid main-side">
      <Panel title="Check results" meta="Newest first" flush>
        <div className="toolbar">
          <label className="visually-hidden" htmlFor="cr-outcome">
            Outcome
          </label>
          <select
            id="cr-outcome"
            className="select sm"
            value={filters.outcome ?? ''}
            onChange={(e) => set({ outcome: e.target.value || undefined })}
          >
            <option value="">All outcomes</option>
            <option value="down">Failed</option>
            <option value="degraded">Degraded</option>
            <option value="up">Up</option>
          </select>
          <label className="visually-hidden" htmlFor="cr-region">
            Region
          </label>
          <select
            id="cr-region"
            className="select sm"
            value={filters.region ?? ''}
            onChange={(e) => set({ region: e.target.value || undefined })}
          >
            <option value="">All regions</option>
            {regions.map((r) => (
              <option key={r} value={r}>
                {regionLabel(r)}
              </option>
            ))}
          </select>
          <label className="visually-hidden" htmlFor="cr-trigger">
            Trigger
          </label>
          <select
            id="cr-trigger"
            className="select sm"
            value={filters.trigger ?? ''}
            onChange={(e) => set({ trigger: e.target.value || undefined })}
          >
            <option value="">Scheduled and manual</option>
            <option value="schedule">Scheduled</option>
            <option value="manual">Manual</option>
            <option value="seed">Synthetic (seeded)</option>
          </select>
        </div>
        {checks.isError && !checks.data ? (
          <ErrorState error={checks.error} onRetry={() => void checks.refetch()} />
        ) : !checks.data ? (
          <SkeletonRows rows={8} />
        ) : checks.data.items.length === 0 ? (
          <Empty title="No checks match">Change the filters, or wait for the next scheduled check.</Empty>
        ) : (
          <div className="table-wrap" style={{ maxHeight: 520 }}>
            <table className="data">
              <thead>
                <tr>
                  <th scope="col">Checked ({tz.split('/').pop()?.replace('_', ' ')})</th>
                  <th scope="col">Result</th>
                  <th scope="col" className="hide-sm">
                    Region
                  </th>
                  <th scope="col" className="num">
                    Latency
                  </th>
                  <th scope="col" className="hide-sm">
                    Error
                  </th>
                </tr>
              </thead>
              <tbody>
                {checks.data.items.map((c) => (
                  <tr key={c.run_id} aria-selected={selected?.run_id === c.run_id}>
                    <td>
                      <button
                        className="btn ghost sm"
                        style={{ paddingLeft: 0 }}
                        onClick={() => setSelected(c)}
                        aria-label={`Show details for check at ${c.checked_at}`}
                      >
                        <Time value={c.checked_at} mode="datetime" />
                      </button>
                      {c.trigger !== 'schedule' && (
                        <span className="pill outline" style={{ marginLeft: 4 }}>
                          {c.trigger === 'seed' ? 'synthetic' : 'manual'}
                        </span>
                      )}
                    </td>
                    <td>
                      <StatusBadge
                        status={c.outcome}
                        label={
                          c.status_code ? `HTTP ${c.status_code}` : c.outcome === 'down' ? 'No response' : undefined
                        }
                      />
                    </td>
                    <td className="hide-sm">{regionLabel(c.region)}</td>
                    <td className="num">{ms(c.latency_ms)}</td>
                    <td className="hide-sm muted">{c.error_category ? errorLabel(c.error_category) : ''}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="table-foot">
          <span>{checks.data ? `${checks.data.items.length} shown` : ''}</span>
          <div className="row">
            <button
              className="btn sm"
              disabled={cursors.length === 0}
              onClick={() => {
                const prev = [...cursors]
                prev.pop()
                setCursors(prev)
                setFilters((f) => ({ ...f, before: prev[prev.length - 1] }))
              }}
            >
              Newer
            </button>
            <button
              className="btn sm"
              disabled={!checks.data?.next_before}
              onClick={() => {
                const nb = checks.data?.next_before
                if (!nb) return
                setCursors((c) => [...c, nb])
                setFilters((f) => ({ ...f, before: nb }))
              }}
            >
              Older
            </button>
          </div>
        </div>
      </Panel>
      <CheckDetail check={selected ?? checks.data?.items[0] ?? null} />
    </div>
  )
}

function CheckDetail({ check }: { check: CheckResult | null }) {
  const { tz } = useWorkspace()
  return (
    <Panel title="Check detail" meta={check ? undefined : 'Select a check'}>
      {!check ? (
        <Empty title="No check selected">Pick a row to see its timings and error.</Empty>
      ) : (
        <div className="stack">
          <div className="row between">
            <StatusBadge status={check.outcome} label={check.status_code ? `HTTP ${check.status_code}` : undefined} />
            <span className="muted num" style={{ fontSize: 12 }}>
              <Time value={check.checked_at} mode="datetime" />
            </span>
          </div>
          {check.timing ? (
            <Waterfall timing={check.timing} />
          ) : (
            <p className="muted" style={{ fontSize: 13 }}>
              {check.synthetic
                ? 'Synthetic seeded checks carry no phase timings.'
                : 'No timings: the request did not complete a connection.'}
            </p>
          )}
          <dl className="kv">
            <dt>Region</dt>
            <dd>{regionLabel(check.region)}</dd>
            <dt>Trigger</dt>
            <dd>
              {check.trigger === 'seed'
                ? 'Synthetic (seeded demo history)'
                : check.trigger === 'manual'
                  ? 'Manual run, not counted in state or uptime'
                  : 'Scheduled'}
            </dd>
            <dt>Scheduled for</dt>
            <dd>
              <Time value={check.scheduled_at} mode="time" /> <span className="faint">({tz.split('/').pop()})</span>
            </dd>
            {check.error_category && (
              <>
                <dt>Error</dt>
                <dd>{errorLabel(check.error_category)}</dd>
              </>
            )}
            {check.error_detail && (
              <>
                <dt>Detail</dt>
                <dd className="mono" style={{ fontSize: 12 }}>
                  {check.error_detail}
                </dd>
              </>
            )}
            <dt>Response size</dt>
            <dd>
              {check.response_bytes === null ? '—' : `${int(check.response_bytes)} bytes`}
              {check.body_truncated && ' (read stopped at 256 KB)'}
            </dd>
            {check.timing?.redirects ? (
              <>
                <dt>Redirects</dt>
                <dd>{check.timing.redirects}</dd>
              </>
            ) : null}
            <dt>Worker</dt>
            <dd className="mono" style={{ fontSize: 12 }}>
              {check.worker_id ?? '—'}
            </dd>
            <dt>Run</dt>
            <dd className="mono" style={{ fontSize: 12 }}>
              {check.run_id}
            </dd>
          </dl>
        </div>
      )}
    </Panel>
  )
}
