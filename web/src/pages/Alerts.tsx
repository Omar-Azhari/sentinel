import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { Pencil, Plus, Send, Trash2 } from 'lucide-react'
import { mutations, useAlerting, useNotifications, useServices, useWsMutation } from '../api/hooks'
import { ApiError } from '../api/client'
import type { AlertRule, Channel, Notification } from '../api/types'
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
  Time,
} from '../components/ui'
import { duration } from '../lib/format'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useReportFreshness, useWorkspace } from '../lib/workspace'

const eventLabels: Record<string, string> = {
  'incident.opened': 'Opened',
  'incident.acknowledged': 'Acknowledged',
  'incident.resolved': 'Resolved',
  test: 'Test',
}
const notifTone: Record<string, string> = {
  sent: 'positive',
  pending: 'info',
  failed: 'warning',
  dead: 'danger',
  suppressed: 'outline',
}

export function AlertsPage() {
  const { role } = useWorkspace()
  const q = useAlerting()
  usePageTitle('Alert rules')
  useReportFreshness(q.dataUpdatedAt)
  const [editing, setEditing] = useState<AlertRule | 'new' | null>(null)
  const [editingChannel, setEditingChannel] = useState<Channel | 'new' | null>(null)
  const ownerReason = needs(role, 'owner')

  return (
    <div className="page">
      <div className="page-head">
        <p>
          Which incident events notify which channel. One notification per incident event, with a cooldown for flapping
          monitors
        </p>
      </div>
      {q.data && !q.data.live_delivery_enabled && (
        <Banner tone="info" title="Local outbox mode">
          Notifications are recorded in the outbox below and never leave this machine. To deliver real email or Slack
          messages, an operator sets <span className="mono">NOTIFY_LIVE_DELIVERY=true</span> (plus{' '}
          <span className="mono">SMTP_ADDR</span> for email) and switches a channel to live delivery. See
          docs/deployment.md.
        </Banner>
      )}
      {q.isError && !q.data ? (
        <Panel>
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        </Panel>
      ) : !q.data ? (
        <Panel>
          <SkeletonRows rows={4} />
        </Panel>
      ) : (
        <>
          <Panel
            title="Rules"
            flush
            tools={
              <ActionButton
                className="btn sm"
                reason={ownerReason ?? (q.data.channels.length === 0 ? 'Add a channel first.' : undefined)}
                onClick={() => setEditing('new')}
              >
                <Plus size={14} aria-hidden /> New rule
              </ActionButton>
            }
          >
            {editing && (
              <RuleForm
                rule={editing === 'new' ? null : editing}
                channels={q.data.channels}
                onDone={() => setEditing(null)}
              />
            )}
            {q.data.rules.length === 0 ? (
              <Empty title="No alert rules">Without a rule, incidents still open but nobody is notified.</Empty>
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th scope="col">Rule</th>
                      <th scope="col">When</th>
                      <th scope="col" className="hide-sm">
                        Channel
                      </th>
                      <th scope="col" className="num hide-lg">
                        Cooldown
                      </th>
                      <th scope="col">
                        <span className="visually-hidden">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {q.data.rules.map((r) => (
                      <RuleRow key={r.id} r={r} onEdit={() => setEditing(r)} />
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>
          <Panel
            title="Channels"
            flush
            tools={
              <ActionButton className="btn sm" reason={ownerReason} onClick={() => setEditingChannel('new')}>
                <Plus size={14} aria-hidden /> New channel
              </ActionButton>
            }
          >
            {editingChannel && (
              <ChannelForm
                channel={editingChannel === 'new' ? null : editingChannel}
                liveAllowed={q.data.live_delivery_enabled}
                onDone={() => setEditingChannel(null)}
              />
            )}
            {q.data.channels.length === 0 ? (
              <Empty title="No channels">Add an email, Slack or webhook channel to receive notifications.</Empty>
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th scope="col">Channel</th>
                      <th scope="col">Type</th>
                      <th scope="col" className="hide-sm">
                        Address
                      </th>
                      <th scope="col">Delivery</th>
                      <th scope="col">
                        <span className="visually-hidden">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {q.data.channels.map((c) => (
                      <ChannelRow key={c.id} c={c} onEdit={() => setEditingChannel(c)} />
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>
        </>
      )}
      <Outbox />
    </div>
  )
}

function RuleRow({ r, onEdit }: { r: AlertRule; onEdit: () => void }) {
  const { role } = useWorkspace()
  const services = useServices()
  const toast = useToast()
  const [del, setDel] = useState(false)
  const remove = useWsMutation(mutations.deleteRule)
  const toggle = useWsMutation(mutations.updateRule)
  const reason = needs(role, 'owner')
  const svc = r.service_id ? services.data?.items.find((s) => s.id === r.service_id)?.name : null
  return (
    <tr>
      <td className="cell-stack">
        <span style={{ fontWeight: 500 }}>{r.name}</span>
        {!r.enabled && <span className="sub">Disabled</span>}
      </td>
      <td className="wrap">
        {r.min_severity.toUpperCase()} or worse{svc ? ` on ${svc}` : ''} ·{' '}
        {r.events.map((e) => eventLabels[e] ?? e).join(', ')}
      </td>
      <td className="hide-sm">{r.channel_name}</td>
      <td className="num hide-lg">{r.cooldown_seconds ? duration(r.cooldown_seconds) : 'None'}</td>
      <td>
        <div className="row" style={{ justifyContent: 'flex-end', gap: 4 }}>
          <ActionButton
            className="btn ghost sm"
            reason={reason}
            onClick={() =>
              toggle.mutate({ id: r.id, body: { enabled: !r.enabled } }, { onError: (e) => toast.error(e) })
            }
          >
            {r.enabled ? 'Disable' : 'Enable'}
          </ActionButton>
          <ActionButton className="btn ghost sm icon" reason={reason} onClick={onEdit} aria-label={`Edit ${r.name}`}>
            <Pencil size={14} aria-hidden />
          </ActionButton>
          <ActionButton
            className="btn ghost sm icon"
            reason={reason}
            onClick={() => setDel(true)}
            aria-label={`Delete ${r.name}`}
          >
            <Trash2 size={14} aria-hidden />
          </ActionButton>
        </div>
        <ConfirmDialog
          open={del}
          title={`Delete “${r.name}”?`}
          tone="danger"
          confirmLabel="Delete rule"
          busy={remove.isPending}
          onCancel={() => setDel(false)}
          onConfirm={() => remove.mutate(r.id, { onSuccess: () => setDel(false), onError: (e) => toast.error(e) })}
        >
          Future incidents stop notifying {r.channel_name} through this rule. Past notifications stay in the outbox.
        </ConfirmDialog>
      </td>
    </tr>
  )
}

function RuleForm({ rule, channels, onDone }: { rule: AlertRule | null; channels: Channel[]; onDone: () => void }) {
  const services = useServices()
  const toast = useToast()
  const [f, setF] = useState({
    name: rule?.name ?? '',
    channel_id: rule?.channel_id ?? channels[0]?.id ?? '',
    service_id: rule?.service_id ?? '',
    min_severity: rule?.min_severity ?? 'sev2',
    events: rule?.events ?? ['incident.opened', 'incident.resolved'],
    cooldown_seconds: String(rule?.cooldown_seconds ?? 600),
    enabled: rule?.enabled ?? true,
  })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const create = useWsMutation(mutations.createRule)
  const update = useWsMutation(mutations.updateRule)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const body = { ...f, service_id: f.service_id || null, cooldown_seconds: Number(f.cooldown_seconds) }
    const opts = {
      onSuccess: () => {
        toast.success(rule ? 'Rule saved.' : 'Rule created.')
        onDone()
      },
      onError: (err: Error) => {
        if (err instanceof ApiError && Object.keys(err.fields).length) setErrors(err.fields)
        else toast.error(err)
      },
    }
    if (rule) update.mutate({ id: rule.id, body }, opts)
    else create.mutate(body, opts)
  }
  return (
    <form onSubmit={submit} className="inline-form" aria-label={rule ? 'Edit rule' : 'New rule'}>
      <div className="form-grid">
        <Field label="Name" htmlFor="rf-name" error={errors.name}>
          <input
            id="rf-name"
            className="input"
            value={f.name}
            maxLength={120}
            onChange={(e) => setF({ ...f, name: e.target.value })}
          />
        </Field>
        <Field label="Channel" htmlFor="rf-channel" error={errors.channel_id}>
          <select
            id="rf-channel"
            className="select"
            value={f.channel_id}
            onChange={(e) => setF({ ...f, channel_id: e.target.value })}
          >
            {channels.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </select>
        </Field>
        <Field label="Minimum severity" htmlFor="rf-sev" error={errors.min_severity}>
          <select
            id="rf-sev"
            className="select"
            value={f.min_severity}
            onChange={(e) => setF({ ...f, min_severity: e.target.value as typeof f.min_severity })}
          >
            <option value="sev1">SEV1 only</option>
            <option value="sev2">SEV2 or worse</option>
            <option value="sev3">Any severity</option>
          </select>
        </Field>
        <Field label="Service" htmlFor="rf-svc" error={errors.service_id}>
          <select
            id="rf-svc"
            className="select"
            value={f.service_id}
            onChange={(e) => setF({ ...f, service_id: e.target.value })}
          >
            <option value="">All services</option>
            {services.data?.items.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </Field>
        <fieldset className="field" style={{ border: 0, padding: 0, margin: 0 }}>
          <legend className="label" style={{ fontSize: 13, fontWeight: 500, marginBottom: 6 }}>
            Events
          </legend>
          <div className="row wrap">
            {(['incident.opened', 'incident.acknowledged', 'incident.resolved'] as const).map((ev) => (
              <label key={ev} className="checkbox" style={{ marginRight: 12 }}>
                <input
                  type="checkbox"
                  checked={f.events.includes(ev)}
                  onChange={(e) =>
                    setF({ ...f, events: e.target.checked ? [...f.events, ev] : f.events.filter((x) => x !== ev) })
                  }
                />
                {eventLabels[ev]}
              </label>
            ))}
          </div>
          {errors.events && <div className="error">{errors.events}</div>}
        </fieldset>
        <Field
          label="Cooldown (seconds)"
          htmlFor="rf-cool"
          error={errors.cooldown_seconds}
          hint="After an opened alert, suppress another for the same monitor for this long."
        >
          <input
            id="rf-cool"
            className="input num"
            type="number"
            min={0}
            max={86400}
            value={f.cooldown_seconds}
            onChange={(e) => setF({ ...f, cooldown_seconds: e.target.value })}
          />
        </Field>
      </div>
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        <button type="button" className="btn" onClick={onDone}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={create.isPending || update.isPending}>
          {rule ? 'Save rule' : 'Create rule'}
        </button>
      </div>
    </form>
  )
}

function ChannelRow({ c, onEdit }: { c: Channel; onEdit: () => void }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [del, setDel] = useState(false)
  const remove = useWsMutation(mutations.deleteChannel)
  const test = useWsMutation(mutations.testChannel)
  const reason = needs(role, 'owner')
  return (
    <tr>
      <td className="cell-stack">
        <span style={{ fontWeight: 500 }}>{c.name}</span>
        {!c.enabled && <span className="sub">Disabled</span>}
      </td>
      <td style={{ textTransform: 'capitalize' }}>{c.type}</td>
      <td className="mono hide-sm" style={{ fontSize: 12 }}>
        {c.target_hint}
      </td>
      <td>
        {c.delivery_mode === 'live' ? (
          <span className="pill warning">Live</span>
        ) : (
          <span className="pill outline">Local outbox</span>
        )}
      </td>
      <td>
        <div className="row" style={{ justifyContent: 'flex-end', gap: 4 }}>
          <ActionButton
            className="btn ghost sm"
            reason={reason}
            disabled={test.isPending}
            onClick={() =>
              test.mutate(c.id, {
                onSuccess: () =>
                  toast.success(
                    `Test notification queued for ${c.name}. It appears in the outbox within a few seconds.`,
                  ),
                onError: (e) => toast.error(e),
              })
            }
          >
            <Send size={12} aria-hidden /> Test
          </ActionButton>
          <ActionButton className="btn ghost sm icon" reason={reason} onClick={onEdit} aria-label={`Edit ${c.name}`}>
            <Pencil size={14} aria-hidden />
          </ActionButton>
          <ActionButton
            className="btn ghost sm icon"
            reason={reason}
            onClick={() => setDel(true)}
            aria-label={`Delete ${c.name}`}
          >
            <Trash2 size={14} aria-hidden />
          </ActionButton>
        </div>
        <ConfirmDialog
          open={del}
          title={`Delete ${c.name}?`}
          tone="danger"
          confirmLabel="Delete channel"
          busy={remove.isPending}
          onCancel={() => setDel(false)}
          onConfirm={() => remove.mutate(c.id, { onSuccess: () => setDel(false), onError: (e) => toast.error(e) })}
        >
          Rules that use this channel are deleted with it. Pending notifications to it will not be delivered.
        </ConfirmDialog>
      </td>
    </tr>
  )
}

function ChannelForm({
  channel,
  liveAllowed,
  onDone,
}: {
  channel: Channel | null
  liveAllowed: boolean
  onDone: () => void
}) {
  const toast = useToast()
  const [f, setF] = useState({
    name: channel?.name ?? '',
    type: channel?.type ?? 'email',
    address: '',
    delivery_mode: channel?.delivery_mode ?? 'local_outbox',
    enabled: channel?.enabled ?? true,
  })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const create = useWsMutation(mutations.createChannel)
  const update = useWsMutation(mutations.updateChannel)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { name: f.name, delivery_mode: f.delivery_mode, enabled: f.enabled }
    if (!channel) body.type = f.type
    if (f.address) body.address = f.address
    const opts = {
      onSuccess: () => {
        toast.success(channel ? 'Channel saved.' : 'Channel created.')
        onDone()
      },
      onError: (err: Error) => {
        if (err instanceof ApiError && Object.keys(err.fields).length) setErrors(err.fields)
        else toast.error(err)
      },
    }
    if (channel) update.mutate({ id: channel.id, body }, opts)
    else create.mutate(body, opts)
  }
  return (
    <form onSubmit={submit} className="inline-form" aria-label={channel ? 'Edit channel' : 'New channel'}>
      <div className="form-grid">
        <Field label="Name" htmlFor="cf-name" error={errors.name}>
          <input
            id="cf-name"
            className="input"
            value={f.name}
            maxLength={120}
            onChange={(e) => setF({ ...f, name: e.target.value })}
          />
        </Field>
        <Field
          label="Type"
          htmlFor="cf-type"
          error={errors.type}
          hint={channel ? 'The type cannot change after creation.' : undefined}
        >
          <select
            id="cf-type"
            className="select"
            value={f.type}
            disabled={!!channel}
            onChange={(e) => setF({ ...f, type: e.target.value as typeof f.type })}
          >
            <option value="email">Email</option>
            <option value="slack">Slack incoming webhook</option>
            <option value="webhook">Generic webhook</option>
          </select>
        </Field>
        <Field
          className="full"
          label={f.type === 'email' ? 'Email address' : 'Webhook URL'}
          htmlFor="cf-addr"
          error={errors.address}
          hint={
            channel
              ? `Stored encrypted; currently ${channel.target_hint}. Leave blank to keep it.`
              : 'Stored encrypted and shown masked afterwards. Webhook URLs must pass the same egress checks as monitors.'
          }
        >
          <input
            id="cf-addr"
            className="input mono"
            type={f.type === 'email' ? 'email' : 'url'}
            autoComplete="off"
            value={f.address}
            onChange={(e) => setF({ ...f, address: e.target.value })}
          />
        </Field>
        <Field
          label="Delivery"
          htmlFor="cf-mode"
          error={errors.delivery_mode}
          hint={liveAllowed ? undefined : 'Live delivery is turned off for this deployment.'}
        >
          <select
            id="cf-mode"
            className="select"
            value={f.delivery_mode}
            onChange={(e) => setF({ ...f, delivery_mode: e.target.value as typeof f.delivery_mode })}
          >
            <option value="local_outbox">Local outbox only</option>
            <option value="live" disabled={!liveAllowed}>
              Live (sends externally)
            </option>
          </select>
        </Field>
      </div>
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        <button type="button" className="btn" onClick={onDone}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={create.isPending || update.isPending}>
          {channel ? 'Save channel' : 'Create channel'}
        </button>
      </div>
    </form>
  )
}

function Outbox() {
  const { ws } = useWorkspace()
  const [status, setStatus] = useState('')
  const q = useNotifications({ status: status || undefined, limit: 50 })
  const [open, setOpen] = useState<Notification | null>(null)
  return (
    <Panel
      title="Outbox"
      meta="Newest first · what was or would be sent"
      flush
      tools={
        <>
          <label htmlFor="ob-status" className="visually-hidden">
            Status
          </label>
          <select id="ob-status" className="select sm" value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">All</option>
            <option value="sent">Sent</option>
            <option value="pending">Pending</option>
            <option value="failed">Retrying</option>
            <option value="dead">Gave up</option>
            <option value="suppressed">Suppressed</option>
          </select>
        </>
      }
    >
      {q.isError && !q.data ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : !q.data ? (
        <SkeletonRows rows={5} />
      ) : q.data.items.length === 0 ? (
        <Empty title="Outbox is empty">Notifications appear here when an incident event matches a rule.</Empty>
      ) : (
        <div className="grid main-side" style={{ gap: 0 }}>
          <div className="table-wrap" style={{ maxHeight: 480 }}>
            <table className="data">
              <thead>
                <tr>
                  <th scope="col">Queued</th>
                  <th scope="col">Notification</th>
                  <th scope="col">Status</th>
                </tr>
              </thead>
              <tbody>
                {q.data.items.map((n) => (
                  <tr key={n.id} aria-selected={open?.id === n.id}>
                    <td>
                      <Time value={n.created_at} mode="datetime" />
                    </td>
                    <td className="cell-stack">
                      <button
                        className="btn ghost sm"
                        style={{ paddingLeft: 0, height: 'auto', textAlign: 'left' }}
                        onClick={() => setOpen(n)}
                      >
                        {n.subject}
                      </button>
                      <span className="sub">
                        {eventLabels[n.event_type] ?? n.event_type} → {n.channel_name ?? 'deleted channel'}
                        {n.incident_id && (
                          <>
                            {' · '}
                            <Link to={`/w/${ws}/incidents/${n.incident_id}`}>INC-{n.incident_number}</Link>
                          </>
                        )}
                      </span>
                    </td>
                    <td>
                      <span className={`pill ${notifTone[n.status] ?? ''}`}>{n.status}</span>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div style={{ borderLeft: '1px solid var(--border)', padding: 16, minWidth: 0 }}>
            {!open ? (
              <p className="muted" style={{ fontSize: 13 }}>
                Select a notification to see exactly what the adapter would send.
              </p>
            ) : (
              <div className="stack" style={{ gap: 10 }}>
                <div className="row between">
                  <strong style={{ fontWeight: 600 }}>{open.subject}</strong>
                  <span className={`pill ${notifTone[open.status] ?? ''}`}>{open.status}</span>
                </div>
                <dl className="kv">
                  <dt>Channel</dt>
                  <dd>
                    {open.channel_name} ({open.channel_type})
                  </dd>
                  <dt>Delivered via</dt>
                  <dd>
                    {open.delivered_via === 'local_outbox'
                      ? 'Local outbox (not sent externally)'
                      : (open.delivered_via ?? 'Not yet')}
                  </dd>
                  <dt>Attempts</dt>
                  <dd>
                    {open.attempts} of {open.max_attempts}
                  </dd>
                  {open.suppressed_reason && (
                    <>
                      <dt>Suppressed</dt>
                      <dd>{open.suppressed_reason}</dd>
                    </>
                  )}
                  {open.last_error && (
                    <>
                      <dt>Last error</dt>
                      <dd>{open.last_error}</dd>
                    </>
                  )}
                  <dt>Dedupe key</dt>
                  <dd className="mono" style={{ fontSize: 11, overflowWrap: 'anywhere' }}>
                    {open.dedupe_key}
                  </dd>
                </dl>
                <pre className="code" aria-label="Message body">
                  {open.body}
                </pre>
              </div>
            )}
          </div>
        </div>
      )}
    </Panel>
  )
}
