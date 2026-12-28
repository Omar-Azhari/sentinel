import { Link, useSearchParams } from 'react-router'
import { useIncidents, useServices } from '../api/hooks'
import { usePageTitle } from '../components/Shell'
import { IncidentState, SeverityPill } from '../components/Status'
import { Empty, ErrorState, Pagination, Segmented, SkeletonRows, Time } from '../components/ui'
import { duration, int } from '../lib/format'
import { useReportFreshness, useWorkspace } from '../lib/workspace'

const PAGE_SIZE = 25

export function IncidentsPage() {
  const { ws } = useWorkspace()
  const [params, setParams] = useSearchParams()
  usePageTitle('Incidents')
  const status = (params.get('status') ?? 'active') as 'active' | 'resolved' | 'all'
  const severity = params.get('severity') ?? ''
  const service = params.get('service') ?? ''
  const page = Number(params.get('page') ?? 1) || 1
  const list = useIncidents({
    status,
    severity: severity || undefined,
    service: service || undefined,
    page,
    page_size: PAGE_SIZE,
  })
  const services = useServices()
  useReportFreshness(list.dataUpdatedAt)
  const update = (k: string, v: string | null) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p)
        if (v) n.set(k, v)
        else n.delete(k)
        if (k !== 'page') n.delete('page')
        return n
      },
      { replace: true },
    )
  const items = list.data?.items ?? []

  return (
    <div className="page">
      <div className="page-head">
        <p>Unacknowledged first, then by severity and age</p>
      </div>
      <section className="panel" aria-label="Incident queue">
        <div className="toolbar">
          <Segmented
            label="Incident status"
            value={status}
            onChange={(v) => update('status', v === 'active' ? null : v)}
            options={[
              { value: 'active', label: 'Active' },
              { value: 'resolved', label: 'Resolved' },
              { value: 'all', label: 'All' },
            ]}
          />
          <label htmlFor="inc-sev" className="visually-hidden">
            Severity
          </label>
          <select
            id="inc-sev"
            className="select sm"
            value={severity}
            onChange={(e) => update('severity', e.target.value || null)}
          >
            <option value="">Any severity</option>
            <option value="sev1">SEV1</option>
            <option value="sev2">SEV2</option>
            <option value="sev3">SEV3</option>
          </select>
          <label htmlFor="inc-svc" className="visually-hidden">
            Service
          </label>
          <select
            id="inc-svc"
            className="select sm"
            value={service}
            onChange={(e) => update('service', e.target.value || null)}
          >
            <option value="">All services</option>
            {services.data?.items.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
          <span className="grow" />
          <span className="muted num" style={{ fontSize: 12 }} aria-live="polite">
            {list.data ? `${int(list.data.total)} incidents` : ''}
          </span>
        </div>
        {list.isError && !list.data ? (
          <ErrorState error={list.error} onRetry={() => void list.refetch()} />
        ) : !list.data ? (
          <SkeletonRows rows={6} label="Loading incidents" />
        ) : items.length === 0 ? (
          status === 'active' && !severity && !service ? (
            <Empty title="No active incidents">
              Every monitor is within its thresholds. Incidents open automatically after consecutive failed checks.
            </Empty>
          ) : (
            <Empty title="No incidents match">Change the filters to see more.</Empty>
          )
        ) : (
          <div className="table-wrap">
            <table className="data" aria-label="Incidents">
              <thead>
                <tr>
                  <th scope="col">Severity</th>
                  <th scope="col">Incident</th>
                  <th scope="col">State</th>
                  <th scope="col" className="hide-sm">
                    Opened
                  </th>
                  <th scope="col" className="num hide-sm">
                    Duration
                  </th>
                  <th scope="col" className="num hide-lg">
                    Failed checks
                  </th>
                  <th scope="col" className="hide-md">
                    Assignee
                  </th>
                </tr>
              </thead>
              <tbody>
                {items.map((i) => (
                  <tr key={i.id}>
                    <td>
                      <SeverityPill severity={i.severity} />
                    </td>
                    <td className="cell-stack wrap">
                      <Link to={`/w/${ws}/incidents/${i.id}`} className="primary-link">
                        INC-{i.number} · {i.title}
                      </Link>
                      <span className="sub">
                        {[i.service_name, i.monitor_name].filter(Boolean).join(' · ') || 'Monitor deleted'}
                        {i.synthetic && ' · synthetic history'}
                      </span>
                    </td>
                    <td className="cell-stack">
                      <IncidentState status={i.status} recovery={i.recovery_state} />
                      {i.resolution === 'manual' && <span className="sub">by hand</span>}
                    </td>
                    <td className="hide-sm">
                      <Time value={i.opened_at} mode="datetime" />
                    </td>
                    <td className="num hide-sm">{duration(i.duration_seconds)}</td>
                    <td className="num hide-lg">{int(i.failure_count)}</td>
                    <td className="hide-md">{i.assignee_name ?? <span className="faint">Unassigned</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {list.data && list.data.total > 0 && (
          <Pagination
            page={page}
            pageSize={PAGE_SIZE}
            total={list.data.total}
            noun="incidents"
            onPage={(p) => update('page', String(p))}
          />
        )}
      </section>
    </div>
  )
}
