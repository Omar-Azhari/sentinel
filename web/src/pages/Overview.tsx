import { Link, useNavigate } from 'react-router'
import { Plus } from 'lucide-react'
import { useOverview } from '../api/hooks'
import type { Incident, Overview, ServiceHealth, WorkspaceEvent } from '../api/types'
import { LatencyChart, MatrixStrip } from '../components/Charts'
import { usePageTitle } from '../components/Shell'
import { IncidentState, SeverityPill, StatusBadge } from '../components/Status'
import { ActionButton, Banner, Empty, ErrorState, Panel, SkeletonBlock, SkeletonRows, Time } from '../components/ui'
import { duration, fmtTime, int, ms, pct, plural } from '../lib/format'
import { useLive } from '../lib/live'
import { needs } from '../lib/session'
import { periodLabels, usePeriod, useReportFreshness, useWorkspace } from '../lib/workspace'

const sectionNames: Record<string, string> = {
  monitors: 'monitor counts',
  incidents: 'incident statistics',
  summary: 'check aggregates',
  timeline: 'latency timeline',
  services: 'service health',
  events: 'activity feed',
  pipeline: 'pipeline health',
}

export function OverviewPage() {
  const { ws, role, tz, info } = useWorkspace()
  const [period] = usePeriod()
  const q = useOverview(period)
  const nav = useNavigate()
  usePageTitle('Overview')
  useReportFreshness(q.dataUpdatedAt, true)
  const d = q.data

  const createBtn = (
    <ActionButton className="btn primary" reason={needs(role, 'engineer')} onClick={() => nav(`/w/${ws}/monitors/new`)}>
      <Plus size={16} aria-hidden /> Create monitor
    </ActionButton>
  )

  if (q.isError && !d) {
    return (
      <div className="page">
        <Panel>
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        </Panel>
      </div>
    )
  }

  const totalMonitors = d ? Object.values(d.monitor_counts).reduce((a, b) => a + b, 0) : 0
  const failedSections = d ? Object.keys(d.errors ?? {}) : []

  return (
    <div className="page">
      <div className="page-head">
        <div className="stack" style={{ gap: 4 }}>
          <h2 style={{ fontSize: 20 }}>{info?.workspace.name ?? 'Overview'}</h2>
          <p>
            {periodLabels[period]} · times in {tz.replace('_', ' ')}
            {d && Date.parse(d.window.to) <= Date.parse(d.generated_at) && (
              <> · window ends {fmtTime(d.window.to, tz, false)}</>
            )}
          </p>
        </div>
        {createBtn}
      </div>

      {d && <PipelineBanner d={d} />}
      {failedSections.length > 0 && (
        <Banner
          tone="warning"
          title="Some figures could not be loaded"
          actions={
            <button className="btn sm" onClick={() => void q.refetch()}>
              Retry
            </button>
          }
        >
          Missing: {failedSections.map((s) => sectionNames[s] ?? s).join(', ')}. Everything else on this page is
          current.
        </Banner>
      )}

      {d && totalMonitors === 0 && !d.errors?.monitors ? (
        <Panel>
          <Empty title="No monitors yet" actions={createBtn}>
            Add an HTTP(S) endpoint to start checking it from {info?.regions.length ?? 1} region
            {(info?.regions.length ?? 1) === 1 ? '' : 's'}. Sentinel opens an incident only after consecutive failures,
            so a single blip will not page anyone.
          </Empty>
        </Panel>
      ) : (
        <>
          <StatStrip d={d} />
          <div className="grid main-side ov-grid">
            <div className="stack">
              <div className="ov-latency">
                <Panel title="Latency and incidents" meta="All monitors · scheduled checks">
                  {!d ? (
                    <SkeletonBlock height={240} label="Loading latency timeline" />
                  ) : d.errors?.timeline ? (
                    <ErrorState error={new Error(d.errors.timeline)} onRetry={() => void q.refetch()} />
                  ) : d.summary && d.summary.checks === 0 ? (
                    <Empty title="No checks in this window">
                      Monitors exist but no scheduled check finished in {periodLabels[period].toLowerCase()}. Check that
                      the worker is running (Settings → System).
                    </Empty>
                  ) : (
                    <LatencyChart
                      title={`Latency for all monitors, ${periodLabels[period].toLowerCase()}`}
                      series={d.series}
                      bands={d.bands}
                      from={d.window.from}
                      to={d.window.to}
                      bucketSeconds={d.window.bucket_seconds}
                      tz={tz}
                      height={240}
                    />
                  )}
                </Panel>
              </div>
              <div className="ov-health">
                <ServiceMatrix d={d} />
              </div>
            </div>
            <div className="stack">
              <div className="ov-incidents">
                <ActiveIncidents d={d} />
              </div>
              <div className="ov-feed">
                <EventFeed d={d} />
              </div>
            </div>
          </div>
        </>
      )}
    </div>
  )
}

function PipelineBanner({ d }: { d: Overview }) {
  const p = d.pipeline
  if (!p || !p.stale) return null
  return (
    <Banner tone="danger" title="Checks may not be running">
      {p.stale_reason || 'No worker has reported recently.'} Figures below stop at the last completed check; nothing
      newer is shown as healthy.
    </Banner>
  )
}

function StatStrip({ d }: { d: Overview | undefined }) {
  if (!d) {
    return (
      <div className="stats" aria-busy="true">
        {Array.from({ length: 6 }).map((_, i) => (
          <div className="stat" key={i}>
            <div className="skeleton" style={{ height: 12, width: 80 }} />
            <div className="skeleton" style={{ height: 22, width: 64, marginTop: 6 }} />
          </div>
        ))}
      </div>
    )
  }
  const s = d.summary
  const inc = d.incidents
  const c = d.monitor_counts
  return (
    <div className="stats" role="list" aria-label="Summary for the selected window">
      <div className="stat" role="listitem">
        <span className="label">Availability</span>
        <span className="value">{s ? pct(s.availability, 3) : '—'}</span>
        <span className="sub num">
          {s ? `${int(s.checks - s.down)} of ${int(s.checks)} checks passed` : 'not loaded'}
        </span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">p95 latency</span>
        <span className="value">{s ? ms(s.p95_ms) : '—'}</span>
        <span className="sub num">
          p50 {s ? ms(s.p50_ms) : '—'} · p99 {s ? ms(s.p99_ms) : '—'}
        </span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">Active incidents</span>
        <span className="value">{inc ? int(inc.active) : '—'}</span>
        <span className="sub">
          {inc
            ? inc.active === 0
              ? 'none open'
              : inc.unacknowledged
                ? `${inc.unacknowledged} unacknowledged`
                : 'all acknowledged'
            : ''}
        </span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">Incidents opened</span>
        <span className="value">{inc ? int(inc.opened_in_window) : '—'}</span>
        <span className="sub">
          {inc && inc.mean_duration_seconds !== null
            ? `mean duration ${duration(inc.mean_duration_seconds)}`
            : 'none resolved in window'}
        </span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">Monitors</span>
        <span className="value">
          {int((c.up ?? 0) + (c.degraded ?? 0))}
          <small>/ {int(Object.values(c).reduce((a, b) => a + b, 0))} up</small>
        </span>
        <span className="sub">
          {[
            c.down ? `${c.down} down` : '',
            c.degraded ? `${c.degraded} degraded` : '',
            c.paused ? `${c.paused} paused` : '',
            c.unknown ? `${c.unknown} no data` : '',
          ]
            .filter(Boolean)
            .join(' · ') || 'all reporting'}
        </span>
      </div>
      <div className="stat" role="listitem">
        <span className="label">Checks</span>
        <span className="value">{s ? int(s.checks) : '—'}</span>
        <span className="sub">
          {s && s.synthetic_checks > 0 ? `${int(s.synthetic_checks)} synthetic (seeded)` : 'all from live checks'}
        </span>
      </div>
    </div>
  )
}

function ServiceMatrix({ d }: { d: Overview | undefined }) {
  const { ws, tz } = useWorkspace()
  const [period] = usePeriod()
  return (
    <Panel title="Service health" meta="Worst current monitor status · failures per bucket · 30-day SLO">
      {!d ? (
        <SkeletonRows rows={5} label="Loading service health" />
      ) : d.errors?.services ? (
        <ErrorState error={new Error(d.errors.services)} />
      ) : d.services.length === 0 ? (
        <Empty title="No services">Services group monitors for the health matrix and the public status page.</Empty>
      ) : (
        <div className="matrix" style={{ margin: '-16px' }}>
          <div className="matrix-row head" aria-hidden>
            <span>Service</span>
            <span className="hide-sm">{periodLabels[period]}</span>
            <span className="num" style={{ textAlign: 'right' }}>
              Availability
            </span>
            <span className="num hide-sm" style={{ textAlign: 'right' }}>
              Budget left
            </span>
          </div>
          {d.services.map((s) => (
            <ServiceRow
              key={s.service_id}
              s={s}
              ws={ws}
              tz={tz}
              bucket={period === '1h' ? '5-minute' : period === '24h' ? 'hourly' : '6-hour'}
            />
          ))}
        </div>
      )}
    </Panel>
  )
}

function ServiceRow({ s, ws, tz, bucket }: { s: ServiceHealth; ws: string; tz: string; bucket: string }) {
  const budget = s.slo?.error_budget_remaining_pct
  return (
    <div className="matrix-row">
      <div className="matrix-name">
        <Link to={`/w/${ws}/monitors?service=${s.service_id}`}>{s.name}</Link>
        <span className="row" style={{ gap: 6, fontSize: 12 }}>
          <StatusBadge status={s.status} />
          <span className="faint">
            · {plural(s.monitor_count, 'monitor')}
            {s.active_incident_id && (
              <>
                {' · '}
                <Link to={`/w/${ws}/incidents/${s.active_incident_id}`} style={{ color: 'var(--destructive)' }}>
                  incident open
                </Link>
              </>
            )}
          </span>
        </span>
      </div>
      <MatrixStrip cells={s.cells} tz={tz} bucketLabel={bucket} />
      <span className="num" style={{ textAlign: 'right' }}>
        {pct(s.availability, 2)}
      </span>
      <span
        className="num hide-sm"
        style={{
          textAlign: 'right',
          color: budget !== null && budget !== undefined && budget < 25 ? 'var(--warning)' : undefined,
        }}
        title={
          s.slo
            ? `Error budget left. Target ${s.slo.availability_target}% over ${s.slo.availability_window_days} days; actual ${pct(s.slo.availability_actual, 3)} from ${int(s.slo.availability_eligible)} checks${budget !== null && budget !== undefined && budget < 0 ? `; budget overspent by ${Math.round(-budget)}%` : ''}`
            : 'No SLO'
        }
      >
        {budget === null || budget === undefined ? '—' : budget < 0 ? 'Exhausted' : `${Math.round(budget)}%`}
      </span>
    </div>
  )
}

function ActiveIncidents({ d }: { d: Overview | undefined }) {
  const { ws } = useWorkspace()
  const list = d?.active_incidents ?? []
  return (
    <Panel
      title="Active incidents"
      meta={d ? `${list.length}` : undefined}
      tools={
        <Link className="btn ghost sm" to={`/w/${ws}/incidents`}>
          Queue
        </Link>
      }
      flush
    >
      {!d ? (
        <SkeletonRows rows={3} label="Loading incidents" />
      ) : d.errors?.incidents ? (
        <ErrorState error={new Error(d.errors.incidents)} />
      ) : list.length === 0 ? (
        <div className="empty" style={{ padding: '20px 16px' }}>
          <h3 className="row">
            <span style={{ color: 'var(--positive)' }} aria-hidden>
              ●
            </span>{' '}
            No active incidents
          </h3>
          <div>New incidents appear here as soon as failures are confirmed.</div>
        </div>
      ) : (
        <ul className="feed" style={{ listStyle: 'none' }}>
          {list.map((i: Incident) => (
            <li key={i.id} style={{ gridTemplateColumns: 'minmax(0,1fr)', gap: 4 }}>
              <div className="row between" style={{ gap: 8 }}>
                <Link to={`/w/${ws}/incidents/${i.id}`} style={{ fontWeight: 500, textDecoration: 'none' }}>
                  INC-{i.number} · {i.monitor_name ?? i.title}
                </Link>
                <SeverityPill severity={i.severity} />
              </div>
              <div className="row wrap" style={{ gap: 8, fontSize: 12 }}>
                <IncidentState status={i.status} recovery={i.recovery_state} />
                <span className="muted">
                  open {duration(i.duration_seconds)} · {int(i.failure_count)} failed checks
                  {i.assignee_name ? ` · ${i.assignee_name}` : ''}
                </span>
              </div>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  )
}

const markFor: Record<string, string> = { critical: '■', warning: '◆', positive: '●', info: '○' }

function EventFeed({ d }: { d: Overview | undefined }) {
  const live = useLive()
  const { tz, ws } = useWorkspace()
  const base = d?.events ?? []
  const seen = new Set(base.map((e) => e.id))
  const fresh = live.recent.filter((e) => !seen.has(e.id))
  // Alert deliveries live in the outbox; the feed keeps to state changes and people's actions.
  const items: (WorkspaceEvent & { fresh?: boolean })[] = [...fresh.map((e) => ({ ...e, fresh: true })), ...base]
    .filter((e) => !e.kind.startsWith('notification.'))
    .slice(0, 12)
  return (
    <Panel
      title="Activity"
      meta={live.state === 'live' ? 'live' : undefined}
      flush
      tools={
        <Link className="btn ghost sm" to={`/w/${ws}/alerts`}>
          Alert outbox
        </Link>
      }
    >
      {!d ? (
        <SkeletonRows rows={6} label="Loading activity" />
      ) : items.length === 0 ? (
        <Empty title="No activity yet">Incident changes, publishes and configuration edits appear here.</Empty>
      ) : (
        <ol className="feed" aria-live="polite" aria-relevant="additions">
          {items.map((e) => (
            <li key={e.id} className={e.fresh ? 'fresh' : undefined}>
              <span className="time">
                <Time value={e.at} mode="time" />
              </span>
              <span className={`mark ${e.severity}`} aria-hidden>
                {markFor[e.severity] ?? '○'}
              </span>
              <span style={{ overflowWrap: 'anywhere' }}>
                {e.severity !== 'info' && <span className="visually-hidden">{e.severity}: </span>}
                {e.summary}
              </span>
            </li>
          ))}
        </ol>
      )}
      {d && (
        <div className="table-foot" style={{ fontSize: 12 }}>
          Times in {tz.replace('_', ' ')}
        </div>
      )}
    </Panel>
  )
}
