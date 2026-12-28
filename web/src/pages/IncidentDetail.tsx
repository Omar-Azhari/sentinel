import { useState, type FormEvent } from 'react'
import { Link, useParams } from 'react-router'
import {
  Bell,
  BellOff,
  Check,
  CircleAlert,
  Globe,
  Lock,
  MessageSquare,
  RotateCcw,
  ShieldCheck,
  Siren,
  UserRound,
} from 'lucide-react'
import { mutations, useIncident, useIncidentSummary, useMembers, useWsMutation } from '../api/hooks'
import { ApiError } from '../api/client'
import type { IncidentDetail, IncidentEvent, Notification } from '../api/types'
import { usePageTitle } from '../components/Shell'
import { IncidentState, SeverityPill, StatusBadge, severityHelp } from '../components/Status'
import {
  ActionButton,
  Banner,
  ConfirmDialog,
  Empty,
  ErrorState,
  Panel,
  SkeletonBlock,
  SkeletonRows,
  Time,
} from '../components/ui'
import { duration, errorLabel, fmtTime, int, ms, regionLabel } from '../lib/format'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useReportFreshness, useWorkspace } from '../lib/workspace'
import { NotFound } from './NotFound'

export function IncidentDetailPage() {
  const { id } = useParams()
  const { ws } = useWorkspace()
  const q = useIncident(id)
  const inc = q.data?.incident
  usePageTitle(inc ? `INC-${inc.number}` : 'Incident', [{ label: 'Incidents', to: `/w/${ws}/incidents` }])
  useReportFreshness(q.dataUpdatedAt)

  if (q.error instanceof ApiError && q.error.status === 404)
    return <NotFound message="This incident does not exist in this workspace." />
  if (q.isError && !q.data)
    return (
      <div className="page">
        <Panel>
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        </Panel>
      </div>
    )
  if (!q.data || !inc)
    return (
      <div className="page">
        <SkeletonBlock height={90} />
        <SkeletonBlock height={320} />
      </div>
    )
  return <IncidentView d={q.data} />
}

function IncidentView({ d }: { d: IncidentDetail }) {
  const { ws, role } = useWorkspace()
  const inc = d.incident
  const toast = useToast()
  const ack = useWsMutation(mutations.acknowledge)
  const resolved = inc.status === 'resolved'
  const monitor = d.monitor
  const stillFailing = !!monitor && monitor.regions.some((r) => r.consecutive_failures > 0)

  return (
    <div className="page">
      <div className="page-head" style={{ alignItems: 'flex-start' }}>
        <div className="stack" style={{ gap: 8, minWidth: 0 }}>
          <div className="row wrap" style={{ gap: 8 }}>
            <SeverityPill severity={inc.severity} />
            <IncidentState status={inc.status} recovery={inc.recovery_state} />
            {inc.synthetic && <span className="pill outline">Synthetic history</span>}
          </div>
          <h2 style={{ fontSize: 20 }}>{inc.title}</h2>
          <div className="muted" style={{ fontSize: 13 }}>
            Opened <Time value={inc.opened_at} mode="datetime" /> · {resolved ? 'lasted' : 'open for'}{' '}
            {duration(inc.duration_seconds)} · {int(inc.failure_count)} failed checks
            {inc.monitor_id && (
              <>
                {' · '}
                <Link to={`/w/${ws}/monitors/${inc.monitor_id}`}>{inc.monitor_name ?? 'monitor'}</Link>
              </>
            )}
          </div>
        </div>
        <div className="row wrap">
          {!resolved && inc.status === 'open' && (
            <ActionButton
              className="btn primary"
              reason={needs(role, 'engineer')}
              disabled={ack.isPending}
              onClick={() =>
                ack.mutate(inc.id, {
                  onSuccess: () =>
                    toast.success(
                      `INC-${inc.number} acknowledged. Repeat open alerts stop; resolve alerts still go out.`,
                    ),
                  onError: (e) => toast.error(e),
                })
              }
            >
              <Check size={16} aria-hidden /> Acknowledge
            </ActionButton>
          )}
          {needs(role, 'engineer') ? (
            <ActionButton className="btn" reason={needs(role, 'engineer')}>
              <Globe size={14} aria-hidden /> Public update
            </ActionButton>
          ) : (
            <Link className="btn" to={`/w/${ws}/status-pages?incident=${inc.id}`}>
              <Globe size={14} aria-hidden /> Public update
            </Link>
          )}
          {!resolved && <ResolveButton d={d} stillFailing={stillFailing} />}
        </div>
      </div>

      {!resolved && inc.recovery_state === 'recovering' && monitor && (
        <Banner tone="info" title="Recovering">
          Checks are passing again. Sentinel resolves the incident after {monitor.monitor.recovery_threshold}{' '}
          consecutive passing checks in every region:{' '}
          {monitor.regions
            .map(
              (r) =>
                `${regionLabel(r.region)} ${Math.min(r.consecutive_successes, monitor.monitor.recovery_threshold)}/${monitor.monitor.recovery_threshold}`,
            )
            .join(', ')}
          .
        </Banner>
      )}
      {resolved && (
        <Banner tone="info" title={inc.resolution === 'manual' ? 'Resolved manually' : 'Resolved automatically'}>
          {inc.resolution === 'manual'
            ? 'An engineer resolved this incident. If the monitor was still failing, a new incident opens only after the failure threshold is met again.'
            : `Resolved after ${monitor?.monitor.recovery_threshold ?? 'the configured number of'} consecutive passing checks in every region.`}{' '}
          Resolved <Time value={inc.resolved_at} mode="datetime" />.
        </Banner>
      )}

      <div className="grid main-side">
        <div className="stack">
          <SummaryPanel id={inc.id} />
          <Panel title="Timeline" meta="Private to this workspace unless marked public">
            <Timeline events={d.events} />
            {!resolved && <NoteForm id={inc.id} />}
            {resolved && <NoteForm id={inc.id} resolved />}
          </Panel>
        </div>
        <div className="stack">
          <Panel title="Details">
            <dl className="kv">
              <dt>Severity</dt>
              <dd>
                <SeveritySelect d={d} />
              </dd>
              <dt>Assignee</dt>
              <dd>
                <AssigneeSelect d={d} />
              </dd>
              <dt>Service</dt>
              <dd>{inc.service_name ?? '—'}</dd>
              <dt>First failure</dt>
              <dd>
                <Time value={inc.first_failure_at} mode="datetime" />
              </dd>
              <dt>Last failure</dt>
              <dd>
                <Time value={inc.last_failure_at} mode="datetime" />
              </dd>
              <dt>Acknowledged</dt>
              <dd>{inc.acknowledged_at ? <Time value={inc.acknowledged_at} mode="datetime" /> : 'Not yet'}</dd>
            </dl>
          </Panel>
          {monitor && (
            <Panel title="Monitor now" flush>
              <table className="data">
                <tbody>
                  {monitor.regions.map((r) => (
                    <tr key={r.region}>
                      <td>{regionLabel(r.region)}</td>
                      <td>
                        <StatusBadge status={r.status} />
                      </td>
                      <td className="num">
                        {r.consecutive_failures
                          ? `${r.consecutive_failures} failing`
                          : `${r.consecutive_successes} passing`}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Panel>
          )}
          <NotificationsPanel items={d.notifications} />
          <EvidenceChecks d={d} />
        </div>
      </div>
    </div>
  )
}

function ResolveButton({ d, stillFailing }: { d: IncidentDetail; stillFailing: boolean }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState('')
  const m = useWsMutation(mutations.resolve)
  const inc = d.incident
  const threshold = d.monitor?.monitor.failure_threshold
  return (
    <>
      <ActionButton className="btn" reason={needs(role, 'engineer')} onClick={() => setOpen(true)}>
        <ShieldCheck size={14} aria-hidden /> Resolve
      </ActionButton>
      <ConfirmDialog
        open={open}
        title={`Resolve INC-${inc.number}?`}
        confirmLabel="Resolve incident"
        busy={m.isPending}
        onCancel={() => setOpen(false)}
        onConfirm={() =>
          m.mutate(
            { id: inc.id, note: note.trim() || undefined },
            {
              onSuccess: (r) => {
                setOpen(false)
                setNote('')
                toast.success(
                  r.result?.during_ongoing_failure
                    ? `Resolved. The monitor is still failing; a new incident opens after ${r.result.failure_threshold} more consecutive failures.`
                    : 'Incident resolved.',
                )
              },
              onError: (e) => toast.error(e),
            },
          )
        }
      >
        {stillFailing ? (
          <p style={{ color: 'var(--warning)' }}>
            The monitor is still failing. Failure counters restart now, so a new incident opens only after{' '}
            {threshold ?? 'the threshold of'} new consecutive failures.
          </p>
        ) : (
          <p>Checks are passing. Resolving now skips the remaining recovery checks.</p>
        )}
        <div className="field" style={{ marginTop: 12 }}>
          <label htmlFor="resolve-note">Resolution note (private, optional)</label>
          <textarea
            id="resolve-note"
            className="textarea"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            maxLength={4000}
          />
        </div>
      </ConfirmDialog>
    </>
  )
}

function SeveritySelect({ d }: { d: IncidentDetail }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const m = useWsMutation(mutations.severity)
  const reason = needs(role, 'engineer')
  return (
    <select
      className="select sm"
      aria-label="Severity"
      value={d.incident.severity}
      disabled={!!reason || m.isPending}
      title={reason ?? severityHelp[d.incident.severity]}
      onChange={(e) =>
        m.mutate({ id: d.incident.id, severity: e.target.value }, { onError: (err) => toast.error(err) })
      }
    >
      <option value="sev1">SEV1 · major outage</option>
      <option value="sev2">SEV2 · partial outage</option>
      <option value="sev3">SEV3 · minor</option>
    </select>
  )
}

function AssigneeSelect({ d }: { d: IncidentDetail }) {
  const { role } = useWorkspace()
  const members = useMembers()
  const toast = useToast()
  const m = useWsMutation(mutations.assign)
  const reason = needs(role, 'engineer')
  const assignable = (members.data?.items ?? []).filter((x) => x.role !== 'viewer')
  return (
    <select
      className="select sm"
      aria-label="Assignee"
      value={d.incident.assignee_user_id ?? ''}
      disabled={!!reason || m.isPending}
      title={reason}
      onChange={(e) =>
        m.mutate(
          { id: d.incident.id, user_id: e.target.value || null },
          { onSuccess: () => toast.success('Assignee updated.'), onError: (err) => toast.error(err) },
        )
      }
    >
      <option value="">Unassigned</option>
      {assignable.map((u) => (
        <option key={u.user_id} value={u.user_id}>
          {u.name}
        </option>
      ))}
    </select>
  )
}

const eventMeta: Record<string, { icon: typeof Siren; cls: string; label: string }> = {
  opened: { icon: Siren, cls: 'critical', label: 'Incident opened' },
  check_failed: { icon: CircleAlert, cls: 'critical', label: 'Recovery interrupted' },
  recovery_detected: { icon: RotateCcw, cls: 'positive', label: 'Recovery detected' },
  acknowledged: { icon: Check, cls: '', label: 'Acknowledged' },
  assigned: { icon: UserRound, cls: '', label: 'Assigned' },
  note: { icon: Lock, cls: 'note', label: 'Private note' },
  severity_changed: { icon: CircleAlert, cls: '', label: 'Severity changed' },
  resolved: { icon: ShieldCheck, cls: 'positive', label: 'Resolved' },
  notification_sent: { icon: Bell, cls: '', label: 'Notification queued' },
  notification_suppressed: { icon: BellOff, cls: '', label: 'Notification suppressed' },
  status_update_published: { icon: Globe, cls: 'public', label: 'Published to status page' },
}

function Timeline({ events }: { events: IncidentEvent[] }) {
  if (!events.length) return <Empty title="No events" />
  return (
    <ol className="timeline">
      {events.map((e) => {
        const meta = eventMeta[e.type] ?? { icon: MessageSquare, cls: '', label: e.type }
        const Icon = meta.icon
        return (
          <li key={e.id}>
            <span className={`node ${meta.cls}`} aria-hidden>
              <Icon size={11} />
            </span>
            <div>
              <div className="entry-head">
                <strong style={{ fontWeight: 500 }}>{meta.label}</strong>
                {e.visibility === 'public' && <span className="pill accent">Public</span>}
                {e.type === 'note' && <span className="pill outline">Never shown publicly</span>}
                <span className="muted">{e.actor_type === 'user' ? (e.actor_name ?? 'A user') : 'Sentinel'}</span>
                <span className="when">
                  <Time value={e.at} mode="datetime" />
                </span>
              </div>
              {e.body && <div className={`entry-body ${e.type === 'note' ? 'note' : ''}`}>{e.body}</div>}
            </div>
          </li>
        )
      })}
    </ol>
  )
}

function NoteForm({ id, resolved }: { id: string; resolved?: boolean }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [body, setBody] = useState('')
  const m = useWsMutation(mutations.note)
  const reason = needs(role, 'engineer')
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!body.trim()) return
    m.mutate({ id, body: body.trim() }, { onSuccess: () => setBody(''), onError: (err) => toast.error(err) })
  }
  if (reason)
    return (
      <p className="faint" style={{ fontSize: 12 }}>
        {reason}
      </p>
    )
  return (
    <form onSubmit={submit} className="stack" style={{ gap: 8, borderTop: '1px solid var(--border)', paddingTop: 12 }}>
      <label htmlFor="note-body" className="row" style={{ gap: 6, fontSize: 13, fontWeight: 500 }}>
        <Lock size={13} aria-hidden /> Add a private note
      </label>
      <textarea
        id="note-body"
        className="textarea"
        value={body}
        onChange={(e) => setBody(e.target.value)}
        maxLength={4000}
        placeholder={
          resolved ? 'Follow-up, root cause, links to the post-incident review…' : 'What you checked, what you changed…'
        }
        aria-describedby="note-hint"
      />
      <div className="row between">
        <span id="note-hint" className="faint" style={{ fontSize: 12 }}>
          Visible to workspace members only. Never included on the public status page.
        </span>
        <button className="btn" type="submit" disabled={!body.trim() || m.isPending}>
          {m.isPending ? 'Adding…' : 'Add note'}
        </button>
      </div>
    </form>
  )
}

function SummaryPanel({ id }: { id: string }) {
  const s = useIncidentSummary(id)
  const { ws, tz } = useWorkspace()
  return (
    <Panel title="Evidence summary" meta={s.data ? `rules-based · ${s.data.generator}` : undefined}>
      {s.isError ? (
        <ErrorState error={s.error} onRetry={() => void s.refetch()} />
      ) : !s.data ? (
        <SkeletonRows rows={4} label="Building summary" />
      ) : (
        <div className="stack" style={{ gap: 12 }}>
          <p style={{ fontSize: 14 }}>{s.data.overview}</p>
          {s.data.facts.length > 0 && (
            <dl className="kv">
              {s.data.facts.map((f) => (
                <div key={f.label} style={{ display: 'contents' }}>
                  <dt>{f.label}</dt>
                  <dd>{f.at ? <Time value={f.at} mode="datetime" /> : f.value}</dd>
                </div>
              ))}
            </dl>
          )}
          {s.data.hypotheses.map((h, i) => (
            <div className="hypothesis" key={i}>
              <div className="row between" style={{ alignItems: 'flex-start', gap: 12 }}>
                <span>{h.statement}</span>
                <span
                  className={`pill ${h.support === 'strong' ? 'positive' : h.support === 'moderate' ? 'info' : 'outline'}`}
                  title="How strongly the cited checks support this"
                >
                  {h.support} support
                </span>
              </div>
              {h.evidence.length > 0 && (
                <div className="evidence" aria-label="Evidence">
                  {h.evidence.slice(0, 8).map((e) =>
                    e.kind === 'incident' ? (
                      <Link key={e.kind + e.id} to={`/w/${ws}/incidents/${e.id}`}>
                        {e.label}
                      </Link>
                    ) : (
                      <span key={e.kind + e.id} title={`${e.kind} ${e.id}`}>
                        {e.at && <>{fmtTime(e.at, tz)} </>}
                        {e.label}
                      </span>
                    ),
                  )}
                  {h.evidence.length > 8 && <span>+{h.evidence.length - 8} more</span>}
                </div>
              )}
            </div>
          ))}
          {s.data.caveats.length > 0 && (
            <ul className="faint" style={{ fontSize: 12, margin: 0, paddingLeft: 18 }}>
              {s.data.caveats.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
          )}
        </div>
      )}
    </Panel>
  )
}

const notifStatus: Record<string, string> = {
  sent: 'positive',
  pending: 'info',
  failed: 'warning',
  dead: 'danger',
  suppressed: 'outline',
}

function NotificationsPanel({ items }: { items: Notification[] }) {
  return (
    <Panel title="Notifications" meta={`${items.length}`} flush>
      {items.length === 0 ? (
        <Empty title="No notifications">No alert rule matched this incident's severity and events.</Empty>
      ) : (
        <ul className="feed">
          {items.map((n) => (
            <li key={n.id} style={{ gridTemplateColumns: 'minmax(0,1fr)', gap: 2 }}>
              <div className="row between">
                <span style={{ fontWeight: 500 }}>
                  {n.event_type.replace('incident.', '')} → {n.channel_name ?? 'deleted channel'}
                </span>
                <span className={`pill ${notifStatus[n.status] ?? ''}`}>{n.status}</span>
              </div>
              <div className="muted" style={{ fontSize: 12 }}>
                {n.status === 'suppressed' ? (
                  n.suppressed_reason
                ) : n.status === 'sent' ? (
                  <>
                    via {n.delivered_via === 'local_outbox' ? 'local outbox (not sent externally)' : n.delivered_via} ·{' '}
                    <Time value={n.sent_at} />
                  </>
                ) : n.last_error ? (
                  `${n.last_error} · attempt ${n.attempts}/${n.max_attempts}`
                ) : (
                  `attempt ${n.attempts}/${n.max_attempts}`
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  )
}

function EvidenceChecks({ d }: { d: IncidentDetail }) {
  const checks = d.checks.slice(0, 15)
  return (
    <Panel title="Failing checks" meta={`latest ${checks.length}`} flush>
      {checks.length === 0 ? (
        <Empty title="No check results kept">
          Raw checks older than the retention window are rolled up into hourly figures.
        </Empty>
      ) : (
        <table className="data">
          <tbody>
            {checks.map((c) => (
              <tr key={c.run_id}>
                <td>
                  <Time value={c.checked_at} mode="time" />
                </td>
                <td>
                  <StatusBadge
                    status={c.outcome}
                    label={c.status_code ? `HTTP ${c.status_code}` : errorLabel(c.error_category)}
                  />
                </td>
                <td className="num">{ms(c.latency_ms)}</td>
                <td className="hide-sm">{c.region}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  )
}
