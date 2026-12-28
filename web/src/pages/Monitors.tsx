import { useEffect, useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { ArrowDown, ArrowUp, ExternalLink, Pencil, Plus, Search, X } from 'lucide-react'
import {
  mutations,
  useChecks,
  useMonitor,
  useMonitors,
  useMonitorStats,
  useServices,
  useWsMutation,
  type MonitorQuery,
} from '../api/hooks'
import type { MonitorListItem } from '../api/types'
import { Sparkline } from '../components/Charts'
import { DeleteMonitorButton, PauseResumeButton, RegionStates, RunNowButton } from '../components/MonitorActions'
import { usePageTitle } from '../components/Shell'
import { StatusBadge } from '../components/Status'
import { ActionButton, Empty, ErrorState, Pagination, SkeletonRows, Tabs, Time } from '../components/ui'
import { errorLabel, hostOf, int, ms, pct, regionLabel } from '../lib/format'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useReportFreshness, useWorkspace } from '../lib/workspace'

const PAGE_SIZE = 25
type SortKey = 'name' | 'status' | 'p95' | 'uptime' | 'last_check' | 'interval'

export function MonitorsPage() {
  const { ws, role } = useWorkspace()
  const [params, setParams] = useSearchParams()
  const nav = useNavigate()
  const toast = useToast()
  usePageTitle('Monitors')

  const query: MonitorQuery = {
    q: params.get('q') ?? undefined,
    status: params.get('status') ?? undefined,
    service: params.get('service') ?? undefined,
    sort: params.get('sort') ?? 'status',
    dir: params.get('dir') ?? 'asc',
    page: Number(params.get('page') ?? 1) || 1,
    page_size: PAGE_SIZE,
  }
  const inspect = params.get('inspect')
  const list = useMonitors(query)
  const services = useServices()
  useReportFreshness(list.dataUpdatedAt)

  const [search, setSearch] = useState(query.q ?? '')
  useEffect(() => {
    const t = window.setTimeout(() => {
      if ((query.q ?? '') !== search.trim()) update({ q: search.trim() || null, page: null })
    }, 300)
    return () => window.clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [search])

  function update(changes: Record<string, string | number | null>) {
    setParams(
      (p) => {
        const next = new URLSearchParams(p)
        for (const [k, v] of Object.entries(changes)) {
          if (v === null || v === '') next.delete(k)
          else next.set(k, String(v))
        }
        return next
      },
      { replace: true },
    )
  }

  const [picked, setSelected] = useState<Set<string>>(new Set())
  const items = useMemo(() => list.data?.items ?? [], [list.data])
  // Only rows on the current page count as selected.
  const selected = useMemo(() => new Set([...picked].filter((id) => items.some((m) => m.id === id))), [picked, items])
  const bulk = useWsMutation(mutations.bulkMonitors)
  const canEdit = !needs(role, 'engineer')

  const sortBy = (k: SortKey) => {
    const same = query.sort === k
    update({ sort: k, dir: same && query.dir === 'asc' ? 'desc' : 'asc', page: null })
  }
  const filtered = !!(query.q || query.status || query.service)

  const doBulk = (action: 'pause' | 'resume') =>
    bulk.mutate(
      { ids: [...selected], action },
      {
        onSuccess: (r) => {
          toast.success(
            `${r.updated} monitor${r.updated === 1 ? '' : 's'} ${action === 'pause' ? 'paused' : 'resumed'}.`,
          )
          setSelected(new Set())
        },
        onError: (e) => toast.error(e),
      },
    )

  return (
    <div className="page">
      <div className="page-head">
        <p>Figures cover the last 24 hours of scheduled checks</p>
        <ActionButton
          className="btn primary"
          reason={needs(role, 'engineer')}
          onClick={() => nav(`/w/${ws}/monitors/new`)}
        >
          <Plus size={16} aria-hidden /> Create monitor
        </ActionButton>
      </div>
      <section className="panel" aria-label="Monitors">
        <div className="toolbar" role="search">
          <div className="search">
            <Search size={14} aria-hidden />
            <label htmlFor="monitor-search" className="visually-hidden">
              Search monitors
            </label>
            <input
              id="monitor-search"
              className="input sm"
              placeholder="Search name or URL"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </div>
          <label htmlFor="f-status" className="visually-hidden">
            Status
          </label>
          <select
            id="f-status"
            className="select sm"
            value={query.status ?? ''}
            onChange={(e) => update({ status: e.target.value, page: null })}
          >
            <option value="">Any status</option>
            <option value="down">Down</option>
            <option value="degraded">Degraded</option>
            <option value="up">Up</option>
            <option value="unknown">No data</option>
            <option value="paused">Paused</option>
          </select>
          <label htmlFor="f-service" className="visually-hidden">
            Service
          </label>
          <select
            id="f-service"
            className="select sm"
            value={query.service ?? ''}
            onChange={(e) => update({ service: e.target.value, page: null })}
          >
            <option value="">All services</option>
            {services.data?.items.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
          {filtered && (
            <button
              className="btn ghost sm"
              onClick={() => {
                setSearch('')
                update({ q: null, status: null, service: null, page: null })
              }}
            >
              <X size={14} aria-hidden /> Clear filters
            </button>
          )}
          <span className="grow" />
          <span className="muted num" style={{ fontSize: 12 }} aria-live="polite">
            {list.data ? `${int(list.data.total)} monitors` : ''}
          </span>
        </div>
        {selected.size > 0 && (
          <div className="bulkbar" role="region" aria-label="Bulk actions">
            <strong className="num">{selected.size} selected</strong>
            <ActionButton
              className="btn sm"
              reason={needs(role, 'engineer')}
              disabled={bulk.isPending}
              onClick={() => doBulk('pause')}
            >
              Pause
            </ActionButton>
            <ActionButton
              className="btn sm"
              reason={needs(role, 'engineer')}
              disabled={bulk.isPending}
              onClick={() => doBulk('resume')}
            >
              Resume
            </ActionButton>
            <button className="btn ghost sm" onClick={() => setSelected(new Set())}>
              Clear selection
            </button>
            {!canEdit && <span className="muted">{needs(role, 'engineer')}</span>}
          </div>
        )}
        {list.isError && !list.data ? (
          <ErrorState error={list.error} onRetry={() => void list.refetch()} />
        ) : !list.data ? (
          <SkeletonRows rows={8} label="Loading monitors" />
        ) : items.length === 0 ? (
          filtered ? (
            <Empty title="No monitors match these filters">Try a different search or clear the filters.</Empty>
          ) : (
            <Empty
              title="No monitors yet"
              actions={
                <ActionButton
                  className="btn primary"
                  reason={needs(role, 'engineer')}
                  onClick={() => nav(`/w/${ws}/monitors/new`)}
                >
                  <Plus size={16} aria-hidden /> Create monitor
                </ActionButton>
              }
            >
              Monitors check an HTTP(S) endpoint on a schedule and open an incident after consecutive failures.
            </Empty>
          )
        ) : (
          <div className="table-wrap">
            <table className="data" aria-label="Monitors" aria-busy={list.isFetching}>
              <thead>
                <tr>
                  <th className="check-col" scope="col">
                    <input
                      type="checkbox"
                      aria-label="Select all monitors on this page"
                      checked={selected.size > 0 && selected.size === items.length}
                      ref={(el) => {
                        if (el) el.indeterminate = selected.size > 0 && selected.size < items.length
                      }}
                      onChange={(e) => setSelected(e.target.checked ? new Set(items.map((m) => m.id)) : new Set())}
                    />
                  </th>
                  <SortTh k="status" label="Status" query={query} onSort={sortBy} />
                  <SortTh k="name" label="Monitor" query={query} onSort={sortBy} />
                  <th scope="col" className="hide-md">
                    Service
                  </th>
                  <SortTh k="interval" label="Regions · interval" query={query} onSort={sortBy} className="hide-lg" />
                  <SortTh k="p95" label="p95 24h" query={query} onSort={sortBy} num />
                  <SortTh k="uptime" label="Uptime 24h" query={query} onSort={sortBy} num className="hide-sm" />
                  <SortTh k="last_check" label="Last check" query={query} onSort={sortBy} className="hide-sm" />
                  <th scope="col" className="hide-md">
                    24h p95 · failures
                  </th>
                </tr>
              </thead>
              <tbody>
                {items.map((m) => (
                  <MonitorRow
                    key={m.id}
                    m={m}
                    selected={selected.has(m.id)}
                    inspected={inspect === m.id}
                    onSelect={(on) =>
                      setSelected((s) => {
                        const n = new Set(s)
                        if (on) n.add(m.id)
                        else n.delete(m.id)
                        return n
                      })
                    }
                    onInspect={() => update({ inspect: m.id })}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
        {list.data && list.data.total > 0 && (
          <Pagination
            page={query.page ?? 1}
            pageSize={PAGE_SIZE}
            total={list.data.total}
            noun="monitors"
            onPage={(p) => update({ page: p })}
          />
        )}
      </section>
      {inspect && <Inspector id={inspect} onClose={() => update({ inspect: null })} />}
    </div>
  )
}

function SortTh({
  k,
  label,
  query,
  onSort,
  num,
  className,
}: {
  k: SortKey
  label: string
  query: MonitorQuery
  onSort: (k: SortKey) => void
  num?: boolean
  className?: string
}) {
  const active = query.sort === k
  const sort = active ? (query.dir === 'asc' ? 'ascending' : 'descending') : 'none'
  return (
    <th scope="col" aria-sort={sort} className={`${num ? 'num' : ''} ${className ?? ''}`}>
      <button className="sort" onClick={() => onSort(k)}>
        {label}
        {active && (query.dir === 'asc' ? <ArrowUp size={12} aria-hidden /> : <ArrowDown size={12} aria-hidden />)}
      </button>
    </th>
  )
}

function MonitorRow({
  m,
  selected,
  inspected,
  onSelect,
  onInspect,
}: {
  m: MonitorListItem
  selected: boolean
  inspected: boolean
  onSelect: (on: boolean) => void
  onInspect: () => void
}) {
  const { ws } = useWorkspace()
  return (
    <tr aria-selected={selected || inspected}>
      <td className="check-col">
        <input
          type="checkbox"
          aria-label={`Select ${m.name}`}
          checked={selected}
          onChange={(e) => onSelect(e.target.checked)}
        />
      </td>
      <td>
        <StatusBadge status={m.status} />
        {m.consecutive_failures > 0 && m.status !== 'down' && (
          <span
            className="faint num"
            style={{ fontSize: 12, marginLeft: 6 }}
            title="Consecutive failures below the incident threshold"
          >
            {m.consecutive_failures}× failing
          </span>
        )}
      </td>
      <td className="cell-stack wrap">
        <Link to={`/w/${ws}/monitors/${m.id}`} className="primary-link">
          {m.name}
        </Link>
        <button
          className="btn ghost sm row-inspect"
          style={{ marginLeft: 6, height: 20 }}
          onClick={onInspect}
          aria-label={`Inspect ${m.name}`}
          title="Open inspector"
        >
          Inspect
        </button>
        <span className="sub mono">
          {m.method} {hostOf(m.target_url)}
          {new URL(m.target_url, 'http://x').pathname !== '/' ? new URL(m.target_url, 'http://x').pathname : ''}
        </span>
      </td>
      <td className="hide-md">{m.service_name ?? <span className="faint">—</span>}</td>
      <td className="hide-lg num">
        {m.regions.join(', ')} · {m.interval_seconds}s
      </td>
      <td className="num">{ms(m.p95_ms_24h)}</td>
      <td className="num hide-sm">{m.checks_24h ? pct(m.uptime_24h, 2) : <span className="faint">—</span>}</td>
      <td className="hide-sm">
        {m.last_check_at ? (
          <span className="row" style={{ gap: 6 }}>
            <Time value={m.last_check_at} />
            {m.last_status_code ? <span className="faint mono">{m.last_status_code}</span> : null}
            {m.last_error_category && <span className="faint">{errorLabel(m.last_error_category)}</span>}
          </span>
        ) : (
          <span className="faint">{m.enabled ? 'waiting for first check' : 'paused'}</span>
        )}
      </td>
      <td className="hide-md">
        <Sparkline cells={m.sparkline} />
      </td>
    </tr>
  )
}

type InspectTab = 'overview' | 'checks' | 'settings'

function Inspector({ id, onClose }: { id: string; onClose: () => void }) {
  const { ws } = useWorkspace()
  const [tab, setTab] = useState<InspectTab>('overview')
  const d = useMonitor(id)
  const stats = useMonitorStats(id, '24h')
  const checks = useChecks(tab === 'checks' ? id : undefined, { limit: 20 })
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])
  const m = d.data?.monitor
  return (
    <>
      <div className="scrim" onClick={onClose} aria-hidden />
      <aside
        className="drawer"
        role="dialog"
        aria-modal="true"
        aria-label={m ? `Inspector: ${m.name}` : 'Monitor inspector'}
      >
        <div className="drawer-head">
          <div style={{ minWidth: 0, flex: 1 }}>
            <h2 style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{m?.name ?? 'Loading…'}</h2>
            {m && (
              <div className="muted mono" style={{ fontSize: 12, overflowWrap: 'anywhere' }}>
                {m.target_url}
              </div>
            )}
          </div>
          <button className="btn ghost icon" onClick={onClose} aria-label="Close inspector" autoFocus>
            <X size={16} aria-hidden />
          </button>
        </div>
        {d.isError ? (
          <ErrorState error={d.error} onRetry={() => void d.refetch()} />
        ) : !d.data || !m ? (
          <SkeletonRows rows={6} />
        ) : (
          <>
            <div className="row wrap" style={{ padding: '12px 16px', gap: 8 }}>
              <StatusBadge status={d.data.status} />
              <span className="grow" style={{ flex: 1 }} />
              <RunNowButton monitor={m} size="sm" />
              <Link className="btn sm" to={`/w/${ws}/monitors/${id}`}>
                <ExternalLink size={14} aria-hidden /> Full details
              </Link>
            </div>
            <Tabs
              idPrefix="insp"
              label="Inspector sections"
              value={tab}
              onChange={setTab}
              tabs={[
                { value: 'overview', label: 'Overview' },
                { value: 'checks', label: 'Checks' },
                { value: 'settings', label: 'Settings' },
              ]}
            />
            <div className="drawer-body" role="tabpanel" id={`insp-panel-${tab}`} aria-labelledby={`insp-tab-${tab}`}>
              {tab === 'overview' && (
                <div className="stack" style={{ padding: 16 }}>
                  <dl className="kv">
                    <dt>Last check</dt>
                    <dd>
                      <Time value={d.data.state.last_check_at} />{' '}
                      {d.data.state.last_status_code && (
                        <span className="mono faint">HTTP {d.data.state.last_status_code}</span>
                      )}
                    </dd>
                    <dt>Latency</dt>
                    <dd className="num">{ms(d.data.state.last_latency_ms)}</dd>
                    <dt>Status since</dt>
                    <dd>
                      <Time value={d.data.state.status_changed_at} mode="datetime" />
                    </dd>
                    <dt>Availability 24h</dt>
                    <dd className="num">{stats.data ? pct(stats.data.summary.availability, 3) : '…'}</dd>
                    <dt>p95 24h</dt>
                    <dd className="num">{stats.data ? ms(stats.data.summary.p95_ms) : '…'}</dd>
                    <dt>Open incident</dt>
                    <dd>
                      {d.data.state.open_incident_id ? (
                        <Link to={`/w/${ws}/incidents/${d.data.state.open_incident_id}`}>View incident</Link>
                      ) : (
                        'None'
                      )}
                    </dd>
                  </dl>
                  <RegionStates regions={d.data.regions} />
                </div>
              )}
              {tab === 'checks' && (
                <div>
                  {!checks.data ? (
                    <SkeletonRows rows={8} />
                  ) : checks.data.items.length === 0 ? (
                    <Empty title="No checks yet">
                      The first scheduled check runs within one interval of creating or resuming the monitor.
                    </Empty>
                  ) : (
                    <table className="data">
                      <thead>
                        <tr>
                          <th scope="col">Time</th>
                          <th scope="col">Result</th>
                          <th scope="col">Region</th>
                          <th scope="col" className="num">
                            Latency
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        {checks.data.items.map((c) => (
                          <tr key={c.run_id}>
                            <td>
                              <Time value={c.checked_at} mode="time" />
                              {c.trigger === 'manual' && (
                                <span className="pill outline" style={{ marginLeft: 6 }}>
                                  manual
                                </span>
                              )}
                            </td>
                            <td>
                              <StatusBadge
                                status={c.outcome}
                                label={
                                  c.outcome === 'down'
                                    ? errorLabel(c.error_category)
                                    : c.status_code
                                      ? `HTTP ${c.status_code}`
                                      : undefined
                                }
                              />
                            </td>
                            <td>{regionLabel(c.region)}</td>
                            <td className="num">{ms(c.latency_ms)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  )}
                </div>
              )}
              {tab === 'settings' && (
                <div className="stack" style={{ padding: 16 }}>
                  <dl className="kv">
                    <dt>Method</dt>
                    <dd className="mono">{m.method}</dd>
                    <dt>Expected status</dt>
                    <dd className="mono">{m.expected_status.join(', ')}</dd>
                    <dt>Interval</dt>
                    <dd>{m.interval_seconds}s</dd>
                    <dt>Timeout</dt>
                    <dd>{ms(m.timeout_ms)}</dd>
                    <dt>Degraded above</dt>
                    <dd>{ms(m.degraded_threshold_ms)}</dd>
                    <dt>Open incident after</dt>
                    <dd>{m.failure_threshold} consecutive failures</dd>
                    <dt>Resolve after</dt>
                    <dd>{m.recovery_threshold} consecutive successes</dd>
                    <dt>Regions</dt>
                    <dd>{m.regions.map(regionLabel).join(', ')}</dd>
                    <dt>Redirects</dt>
                    <dd>{m.follow_redirects ? 'Followed (max 5, each re-checked)' : 'Not followed'}</dd>
                    <dt>Auth header</dt>
                    <dd>{m.auth_header_name ? <span className="mono">{m.auth_header_name}: ••••••</span> : 'None'}</dd>
                  </dl>
                  <InspectorSettingsActions id={id} />
                </div>
              )}
            </div>
          </>
        )}
      </aside>
    </>
  )
}

function InspectorSettingsActions({ id }: { id: string }) {
  const { ws, role } = useWorkspace()
  const nav = useNavigate()
  const d = useMonitor(id)
  if (!d.data) return null
  const m = d.data.monitor
  return (
    <div className="row wrap">
      <ActionButton
        className="btn"
        reason={needs(role, 'engineer')}
        onClick={() => nav(`/w/${ws}/monitors/${id}/edit`)}
      >
        <Pencil size={14} aria-hidden /> Edit
      </ActionButton>
      <PauseResumeButton monitor={m} />
      <DeleteMonitorButton monitor={m} />
    </div>
  )
}
