import { useState, type FormEvent } from 'react'
import type { WorkspaceInfo } from '../api/types'
import { Link, useSearchParams } from 'react-router'
import { Copy } from 'lucide-react'
import { mutations, useAuditLog, useDemoTarget, useMembers, useSystem, useWsMutation } from '../api/hooks'
import { ApiError } from '../api/client'
import { usePageTitle } from '../components/Shell'
import {
  ActionButton,
  Banner,
  ConfirmDialog,
  Empty,
  ErrorState,
  Field,
  Panel,
  SkeletonRows,
  Tabs,
  Time,
} from '../components/ui'
import { int, regionLabel, tzAbbr } from '../lib/format'
import { needs, roleLabel, useSession } from '../lib/session'
import { useToast } from '../lib/toast'
import { useReportFreshness, useWorkspace } from '../lib/workspace'

type Tab = 'general' | 'members' | 'system' | 'demo' | 'audit'

export function SettingsPage() {
  const { info, role } = useWorkspace()
  const [params, setParams] = useSearchParams()
  usePageTitle('Settings')
  const tabs: { value: Tab; label: string }[] = [
    { value: 'general', label: 'Workspace' },
    { value: 'members', label: 'Members' },
    ...(needs(role, 'engineer') ? [] : [{ value: 'system' as Tab, label: 'System' }]),
    ...(info?.demo_mode ? [{ value: 'demo' as Tab, label: 'Demo controls' }] : []),
    ...(needs(role, 'owner') ? [] : [{ value: 'audit' as Tab, label: 'Audit log' }]),
  ]
  const requested = (params.get('tab') ?? 'general') as Tab
  const tab = tabs.some((t) => t.value === requested) ? requested : 'general'
  return (
    <div className="page">
      <Tabs
        idPrefix="set"
        label="Settings sections"
        value={tab}
        tabs={tabs}
        onChange={(t) => setParams({ tab: t }, { replace: true })}
      />
      <div role="tabpanel" id={`set-panel-${tab}`} aria-labelledby={`set-tab-${tab}`} className="stack">
        {tab === 'general' && <General />}
        {tab === 'members' && <Members />}
        {tab === 'system' && <System />}
        {tab === 'demo' && <Demo />}
        {tab === 'audit' && <Audit />}
      </div>
    </div>
  )
}

const zones = [
  'Australia/Sydney',
  'Australia/Melbourne',
  'Australia/Brisbane',
  'Australia/Adelaide',
  'Australia/Perth',
  'Australia/Hobart',
  'Pacific/Auckland',
  'Asia/Singapore',
  'UTC',
]

function General() {
  const { info } = useWorkspace()
  if (!info) return <SkeletonRows rows={4} />
  // Remount the form when the saved values change so it starts from them.
  return <GeneralForm key={`${info.workspace.name}|${info.workspace.display_timezone}`} info={info} />
}

function GeneralForm({ info }: { info: WorkspaceInfo }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const save = useWsMutation(mutations.updateSettings)
  const [name, setName] = useState(info.workspace.name)
  const [tz, setTz] = useState(info.workspace.display_timezone)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const reason = needs(role, 'owner')
  const dirty = name !== info.workspace.name || tz !== info.workspace.display_timezone
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setErrors({})
    save.mutate(
      { name, display_timezone: tz },
      {
        onSuccess: () => toast.success('Workspace settings saved.'),
        onError: (err) =>
          err instanceof ApiError && Object.keys(err.fields).length ? setErrors(err.fields) : toast.error(err),
      },
    )
  }
  return (
    <div className="grid main-side">
      <Panel title="Workspace">
        <form onSubmit={submit} className="stack">
          {reason && (
            <Banner tone="info" title="Read-only access">
              {reason}
            </Banner>
          )}
          <fieldset disabled={!!reason} className="stack" style={{ border: 0, padding: 0, margin: 0 }}>
            <Field label="Name" htmlFor="ws-name" error={errors.name}>
              <input
                id="ws-name"
                className="input"
                value={name}
                maxLength={80}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            <Field
              label="Display time zone"
              htmlFor="ws-tz"
              error={errors.display_timezone}
              hint="Only changes how times are shown. Sentinel stores and computes everything in UTC."
            >
              <select id="ws-tz" className="select" value={tz} onChange={(e) => setTz(e.target.value)}>
                {[...new Set([tz, ...zones])].map((z) => (
                  <option key={z} value={z}>
                    {z.replace('_', ' ')} ({tzAbbr(z)})
                  </option>
                ))}
              </select>
            </Field>
            <div className="row" style={{ justifyContent: 'flex-end' }}>
              <button className="btn primary" type="submit" disabled={!dirty || save.isPending}>
                Save
              </button>
            </div>
          </fieldset>
        </form>
      </Panel>
      <Panel title="Limits for this deployment">
        <dl className="kv">
          <dt>Workspace id</dt>
          <dd className="mono">{info.workspace.slug}</dd>
          <dt>Monitors</dt>
          <dd>Up to {info.max_monitors}</dd>
          <dt>Fastest interval</dt>
          <dd>{info.min_interval_seconds} seconds</dd>
          <dt>Regions</dt>
          <dd>{info.regions.map(regionLabel).join(', ')}</dd>
          <dt>Raw check retention</dt>
          <dd>{info.raw_retention_days} days, then hourly rollups</dd>
          <dt>Notifications</dt>
          <dd>{info.live_notifications ? 'Live delivery allowed' : 'Local outbox only'}</dd>
          <dt>Mode</dt>
          <dd>{info.demo_mode ? 'Demo (seeded synthetic data, local test target)' : 'Standard'}</dd>
        </dl>
      </Panel>
    </div>
  )
}

function Members() {
  const { role } = useWorkspace()
  const { state } = useSession()
  const me = state.status === 'authed' ? state.session.user.id : null
  const q = useMembers()
  const toast = useToast()
  const set = useWsMutation(mutations.setRole)
  const [pending, setPending] = useState<{ userId: string; name: string; role: string } | null>(null)
  const reason = needs(role, 'owner')
  return (
    <Panel title="Members" meta="Roles apply to this workspace only" flush>
      <div className="role-help">
        <span>
          <strong>Viewer</strong> reads dashboards and incidents.
        </span>
        <span>
          <strong>Engineer</strong> also manages monitors, handles incidents and drafts status updates.
        </span>
        <span>
          <strong>Owner</strong> also publishes status pages, manages alerting, members and deletes monitors.
        </span>
      </div>
      {q.isError && !q.data ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : !q.data ? (
        <SkeletonRows rows={3} />
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col" className="hide-sm">
                Email
              </th>
              <th scope="col">Role</th>
              <th scope="col" className="hide-sm">
                Joined
              </th>
            </tr>
          </thead>
          <tbody>
            {q.data.items.map((m) => (
              <tr key={m.user_id}>
                <td>
                  {m.name} {m.user_id === me && <span className="faint">(you)</span>}
                </td>
                <td className="hide-sm mono" style={{ fontSize: 12 }}>
                  {m.email}
                </td>
                <td>
                  <select
                    className="select sm"
                    aria-label={`Role for ${m.name}`}
                    value={m.role}
                    disabled={!!reason || set.isPending}
                    title={reason}
                    onChange={(e) => setPending({ userId: m.user_id, name: m.name, role: e.target.value })}
                  >
                    <option value="owner">{roleLabel.owner}</option>
                    <option value="engineer">{roleLabel.engineer}</option>
                    <option value="viewer">{roleLabel.viewer}</option>
                  </select>
                </td>
                <td className="hide-sm">
                  <Time value={m.joined_at} mode="datetime" />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="faint" style={{ fontSize: 12, padding: '10px 16px' }}>
        Inviting new members is not implemented in this build; accounts come from the seed.
      </p>
      <ConfirmDialog
        open={!!pending}
        title={pending ? `Change ${pending.name} to ${roleLabel[pending.role as keyof typeof roleLabel]}?` : ''}
        confirmLabel="Change role"
        busy={set.isPending}
        onCancel={() => setPending(null)}
        onConfirm={() =>
          pending &&
          set.mutate(
            { userId: pending.userId, role: pending.role },
            {
              onSuccess: () => {
                toast.success(
                  `${pending.name} is now ${roleLabel[pending.role as keyof typeof roleLabel].toLowerCase()}.`,
                )
                setPending(null)
              },
              onError: (e) => {
                toast.error(e)
                setPending(null)
              },
            },
          )
        }
      >
        The change applies to their next request. A workspace must keep at least one owner.
      </ConfirmDialog>
    </Panel>
  )
}

function System() {
  const q = useSystem(true)
  useReportFreshness(q.dataUpdatedAt)
  if (q.isError && !q.data)
    return (
      <Panel>
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      </Panel>
    )
  if (!q.data)
    return (
      <Panel>
        <SkeletonRows rows={6} />
      </Panel>
    )
  const s = q.data
  const errs = Object.entries(s.errors ?? {})
  return (
    <>
      {s.pipeline?.stale && (
        <Banner tone="danger" title="Pipeline is stale">
          {s.pipeline.stale_reason ?? 'No worker heartbeat recently.'} Dashboards show the last data received.
        </Banner>
      )}
      {errs.length > 0 && (
        <Banner tone="warning" title="Some figures could not be loaded">
          {errs.map(([k, v]) => `${k}: ${v}`).join(' · ')}
        </Banner>
      )}
      <div className="stats" role="list" aria-label="Pipeline counters">
        <div className="stat" role="listitem">
          <span className="label">Workers alive</span>
          <span className="value">{s.pipeline?.workers_alive ?? 0}</span>
          <span className="sub">heartbeat within 30s</span>
        </div>
        <div className="stat" role="listitem">
          <span className="label">Runs queued</span>
          <span className="value">{int(s.runs?.queued)}</span>
          <span className="sub">
            {s.runs?.oldest_queued_at ? (
              <>
                oldest <Time value={s.runs.oldest_queued_at} />
              </>
            ) : (
              'none waiting'
            )}
          </span>
        </div>
        <div className="stat" role="listitem">
          <span className="label">Running</span>
          <span className="value">{int(s.runs?.running)}</span>
          <span className="sub">{int(s.runs?.expired_leases)} expired leases</span>
        </div>
        <div className="stat" role="listitem">
          <span className="label">Completed, 1h</span>
          <span className="value">{int(s.runs?.completed_1h)}</span>
          <span className="sub">
            {int(s.runs?.failed_24h)} gave up · {int(s.runs?.abandoned_24h)} abandoned (24h)
          </span>
        </div>
        <div className="stat" role="listitem">
          <span className="label">Notifications</span>
          <span className="value">{int(s.runs?.pending_notifications)}</span>
          <span className="sub">pending · {int(s.runs?.dead_notifications_24h)} gave up (24h)</span>
        </div>
        <div className="stat" role="listitem">
          <span className="label">Live streams</span>
          <span className="value">{int(s.sse_clients)}</span>
          <span className="sub">SSE clients on this API</span>
        </div>
      </div>
      <div className="grid halves">
        <Panel title="Workers" meta="Heartbeats every 5s" flush>
          {!s.workers?.length ? (
            <Empty title="No workers reporting">
              Start the worker process. Scheduled checks queue until one claims them.
            </Empty>
          ) : (
            <table className="data">
              <thead>
                <tr>
                  <th scope="col">Worker</th>
                  <th scope="col">Last seen</th>
                  <th scope="col" className="num">
                    In flight
                  </th>
                  <th scope="col" className="num">
                    Processed
                  </th>
                  <th scope="col" className="num hide-sm">
                    Duplicates dropped
                  </th>
                </tr>
              </thead>
              <tbody>
                {s.workers.map((w) => (
                  <tr key={w.worker_id}>
                    <td className="cell-stack">
                      <span className="mono" style={{ fontSize: 12 }}>
                        {w.worker_id}
                      </span>
                      <span className="sub">
                        {regionLabel(w.region)} · v{w.version} · up since <Time value={w.started_at} />
                      </span>
                    </td>
                    <td>
                      <Time value={w.last_seen_at} />
                    </td>
                    <td className="num">
                      {w.inflight}/{w.concurrency}
                    </td>
                    <td className="num">{int(w.processed)}</td>
                    <td className="num hide-sm">{int(w.duplicates_dropped)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <p className="faint" style={{ fontSize: 12, padding: '8px 16px 12px' }}>
            Counters reset when a worker restarts. Duplicates dropped are deliveries rejected because another attempt
            already held or finished the run.
          </p>
        </Panel>
        <Panel title="Queues" meta="Redis streams per region" flush>
          <table className="data">
            <thead>
              <tr>
                <th scope="col">Region</th>
                <th scope="col" className="num">
                  Stream entries
                </th>
                <th scope="col" className="num">
                  Unacknowledged
                </th>
                <th scope="col" className="num">
                  Consumers
                </th>
              </tr>
            </thead>
            <tbody>
              {s.queues.map((qq) => (
                <tr key={qq.region}>
                  <td>{regionLabel(qq.region)}</td>
                  <td className="num">{int(qq.length)}</td>
                  <td className="num">{int(qq.pending)}</td>
                  <td className="num">{int(qq.consumers)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="faint" style={{ fontSize: 12, padding: '8px 16px 12px' }}>
            Streams keep recent acknowledged entries up to a cap, so entries is not a backlog. Postgres is the source of
            truth: “Runs queued” above is the real backlog.
          </p>
        </Panel>
      </div>
      <Panel title="Runs that did not complete" meta="Last 24 hours" flush>
        {!s.problem_runs?.length ? (
          <Empty title="No failed or abandoned runs" />
        ) : (
          <table className="data">
            <thead>
              <tr>
                <th scope="col">Scheduled</th>
                <th scope="col">Monitor</th>
                <th scope="col">Outcome</th>
                <th scope="col" className="hide-sm">
                  Reason
                </th>
              </tr>
            </thead>
            <tbody>
              {s.problem_runs.map((r) => (
                <tr key={r.id}>
                  <td>
                    <Time value={r.scheduled_at} mode="datetime" />
                  </td>
                  <td className="cell-stack">
                    <span>{r.monitor_name}</span>
                    <span className="sub">
                      {regionLabel(r.region)} · {r.trigger}
                    </span>
                  </td>
                  <td>
                    <span className={`pill ${r.status === 'failed' ? 'warning' : 'outline'}`}>
                      {r.status === 'failed' ? `gave up after ${r.attempts}` : r.status}
                    </span>
                  </td>
                  <td className="hide-sm muted" style={{ fontSize: 12 }}>
                    {r.last_error}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Panel>
    </>
  )
}

const modeHelp: Record<string, string> = {
  healthy: 'Responds 200 after its normal base latency.',
  slow: 'Responds 200 after 1.4–2.3 s, above the default degraded threshold.',
  failing: 'Responds 503 within about 25 ms.',
  timeout: 'Holds the request for 30 s, past any monitor timeout.',
  flapping: 'Alternates two successes and two 503s.',
}

function Demo() {
  const { ws, role } = useWorkspace()
  const q = useDemoTarget(true)
  const toast = useToast()
  const setMode = useWsMutation(mutations.setTargetMode)
  const dup = useWsMutation(mutations.duplicateJobs)
  const reason = needs(role, 'engineer')
  return (
    <>
      <Banner tone="info" title="Local test target">
        These controls change the behaviour of the bundled test target at <span className="mono">127.0.0.1:8090</span>.
        It exists only in development and demo mode; the API refuses these calls in production. Seeded monitors point at
        it.
      </Banner>
      <div className="grid halves">
        <Panel title="Target behaviour" flush>
          {q.isError && !q.data ? (
            <ErrorState error={q.error} onRetry={() => void q.refetch()} />
          ) : !q.data ? (
            <SkeletonRows rows={5} />
          ) : (
            <table className="data">
              <thead>
                <tr>
                  <th scope="col">Service path</th>
                  <th scope="col">Mode</th>
                  <th scope="col" className="hide-sm">
                    Changed
                  </th>
                </tr>
              </thead>
              <tbody>
                {q.data.services.map((s) => (
                  <tr key={s.service}>
                    <td className="mono">/{s.service}</td>
                    <td>
                      <select
                        className="select sm"
                        aria-label={`Mode for ${s.service}`}
                        value={
                          setMode.isPending && setMode.variables?.service === s.service
                            ? setMode.variables.mode
                            : s.mode
                        }
                        disabled={!!reason || setMode.isPending}
                        title={reason ?? modeHelp[s.mode]}
                        onChange={(e) => {
                          const mode = e.target.value
                          setMode.mutate(
                            { service: s.service, mode },
                            {
                              onSuccess: () => toast.success(`/${s.service} is now ${mode}. ${modeHelp[mode] ?? ''}`),
                              onError: (err) => toast.error(err),
                            },
                          )
                        }}
                      >
                        {q.data.modes.map((m) => (
                          <option key={m} value={m}>
                            {m}
                          </option>
                        ))}
                      </select>
                    </td>
                    <td className="hide-sm">
                      <Time value={s.changed_at} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <dl className="kv" style={{ padding: 16, fontSize: 12 }}>
            {Object.entries(modeHelp).map(([k, v]) => (
              <div key={k} style={{ display: 'contents' }}>
                <dt className="mono">{k}</dt>
                <dd>{v}</dd>
              </div>
            ))}
          </dl>
        </Panel>
        <Panel title="Delivery safety check">
          <div className="stack">
            <p style={{ fontSize: 13 }}>
              Sends every queued and recent scheduled run to the workers a second time. Each run is claimed with a
              fenced token, so duplicates are dropped and no check is counted twice. Watch “Duplicates dropped” on the
              System tab.
            </p>
            <div>
              <ActionButton
                className="btn"
                reason={reason}
                disabled={dup.isPending}
                onClick={() =>
                  dup.mutate(undefined, {
                    onSuccess: (r) => toast.success(`Re-sent ${r.messages_sent} queue messages for ${r.runs} runs.`),
                    onError: (e) => toast.error(e),
                  })
                }
              >
                <Copy size={14} aria-hidden /> Send duplicate jobs
              </ActionButton>
            </div>
            <p className="faint" style={{ fontSize: 12 }}>
              To test worker restarts, stop and start the worker process; see the{' '}
              <Link to={`/w/${ws}/settings?tab=system`}>System tab</Link> and docs/runbook.md.
            </p>
          </div>
        </Panel>
      </div>
    </>
  )
}

function Audit() {
  const q = useAuditLog(true)
  if (q.isError && !q.data)
    return (
      <Panel>
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      </Panel>
    )
  return (
    <Panel title="Audit log" meta="Latest 100 actions" flush>
      {!q.data ? (
        <SkeletonRows rows={6} />
      ) : q.data.items.length === 0 ? (
        <Empty title="No actions recorded yet" />
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th scope="col">When</th>
                <th scope="col">Who</th>
                <th scope="col">Action</th>
                <th scope="col" className="hide-md">
                  Details
                </th>
              </tr>
            </thead>
            <tbody>
              {q.data.items.map((a) => (
                <tr key={a.id}>
                  <td>
                    <Time value={a.at} mode="datetime" />
                  </td>
                  <td>{a.actor_name ?? <span className="faint">Sentinel</span>}</td>
                  <td className="mono" style={{ fontSize: 12 }}>
                    {a.action}
                  </td>
                  <td
                    className="hide-md mono faint"
                    style={{
                      fontSize: 11,
                      maxWidth: 420,
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                    title={JSON.stringify(a.details)}
                  >
                    {Object.keys(a.details).length ? JSON.stringify(a.details) : ''}
                    {a.request_id && ` · req ${a.request_id}`}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  )
}
