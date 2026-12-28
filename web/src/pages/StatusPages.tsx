import { useMemo, useState, type FormEvent } from 'react'
import { Link, Navigate, useParams, useSearchParams } from 'react-router'
import { ArrowDown, ArrowUp, ExternalLink, Eye, Globe, Plus, Send, Trash2 } from 'lucide-react'
import {
  mutations,
  useIncident,
  useIncidents,
  useStatusPage,
  useStatusPages,
  useStatusPreview,
  useWsMutation,
} from '../api/hooks'
import { ApiError } from '../api/client'
import type { PublicComponentConfig, StatusIncident, StatusPageDetail, StatusUpdate } from '../api/types'
import { PublicStatusView } from '../components/PublicStatusView'
import { usePageTitle } from '../components/Shell'
import {
  ActionButton,
  Banner,
  ConfirmDialog,
  Empty,
  ErrorState,
  Field,
  Panel,
  SkeletonBlock,
  SkeletonRows,
  Tabs,
  Time,
} from '../components/ui'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useReportFreshness, useWorkspace } from '../lib/workspace'
import { NotFound } from './NotFound'

export function StatusPagesPage() {
  const { ws } = useWorkspace()
  const [params] = useSearchParams()
  const list = useStatusPages()
  usePageTitle('Status pages')
  useReportFreshness(list.dataUpdatedAt)
  const items = list.data?.items ?? []
  const incident = params.get('incident')
  if (incident && items.length === 1)
    return <Navigate to={`/w/${ws}/status-pages/${items[0].id}?tab=incidents&incident=${incident}`} replace />

  return (
    <div className="page">
      <div className="page-head">
        <p>
          Edits stay in draft until you publish. Monitor names, URLs, error details and private notes are never shown
        </p>
      </div>
      <section className="panel" aria-label="Status pages">
        {list.isError && !list.data ? (
          <ErrorState error={list.error} onRetry={() => void list.refetch()} />
        ) : !list.data ? (
          <SkeletonRows rows={2} />
        ) : items.length === 0 ? (
          <Empty title="No status pages">
            Status pages are created with the workspace seed. Run the seed command to create one.
          </Empty>
        ) : (
          <table className="data">
            <thead>
              <tr>
                <th scope="col">Page</th>
                <th scope="col">Public address</th>
                <th scope="col">Published</th>
                <th scope="col">Draft</th>
              </tr>
            </thead>
            <tbody>
              {items.map((p) => (
                <tr key={p.id}>
                  <td>
                    <Link
                      className="primary-link"
                      to={`/w/${ws}/status-pages/${p.id}${incident ? `?tab=incidents&incident=${incident}` : ''}`}
                    >
                      {p.title}
                    </Link>
                  </td>
                  <td>
                    <a href={`/status/${p.slug}`} target="_blank" rel="noreferrer" className="mono">
                      /status/{p.slug} <ExternalLink size={12} aria-hidden />
                      <span className="visually-hidden"> (opens in a new tab)</span>
                    </a>
                  </td>
                  <td>
                    {p.published_at ? (
                      <Time value={p.published_at} mode="datetime" />
                    ) : (
                      <span className="faint">Never published</span>
                    )}
                  </td>
                  <td>
                    {p.has_unpublished_changes ? (
                      <span className="pill warning">Unpublished changes</span>
                    ) : (
                      <span className="faint">Matches published</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </div>
  )
}

type Tab = 'page' | 'incidents'

export function StatusPageEditor() {
  const { id } = useParams()
  const { ws } = useWorkspace()
  const [params, setParams] = useSearchParams()
  const tab = (params.get('tab') ?? 'page') as Tab
  const q = useStatusPage(id)
  usePageTitle(q.data?.page.title ?? 'Status page', [{ label: 'Status pages', to: `/w/${ws}/status-pages` }])
  useReportFreshness(q.dataUpdatedAt)

  if (q.error instanceof ApiError && q.error.status === 404)
    return <NotFound message="This status page does not exist." />
  if (q.isError && !q.data)
    return (
      <div className="page">
        <Panel>
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        </Panel>
      </div>
    )
  if (!q.data)
    return (
      <div className="page">
        <SkeletonBlock height={480} />
      </div>
    )
  const d = q.data
  return (
    <div className="page">
      <EditorHead d={d} />
      <div className="grid" style={{ gridTemplateColumns: 'minmax(0, 1fr) minmax(0, 1fr)' }} data-split>
        <div className="stack">
          <Tabs
            idPrefix="sp"
            label="Status page sections"
            value={tab}
            onChange={(t) =>
              setParams(
                (p) => {
                  const n = new URLSearchParams(p)
                  n.set('tab', t)
                  return n
                },
                { replace: true },
              )
            }
            tabs={[
              { value: 'page', label: 'Page and components' },
              {
                value: 'incidents',
                label: `Incidents and updates (${d.incidents.filter((i) => !i.resolved_at).length} open)`,
              },
            ]}
          />
          <div role="tabpanel" id={`sp-panel-${tab}`} aria-labelledby={`sp-tab-${tab}`} className="stack">
            {tab === 'page' ? <DraftEditor key={d.page.draft_updated_at} d={d} /> : <IncidentsEditor d={d} />}
          </div>
        </div>
        <Preview id={d.page.id} />
      </div>
    </div>
  )
}

function EditorHead({ d }: { d: StatusPageDetail }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [confirm, setConfirm] = useState(false)
  const publish = useWsMutation(mutations.publishPage)
  const p = d.page
  const included = d.components.filter((c) => c.draft_included)
  const changes = useMemo(() => describeChanges(d), [d])
  return (
    <>
      <div className="page-head">
        <div className="stack" style={{ gap: 6 }}>
          <div className="row wrap" style={{ gap: 8 }}>
            {p.published_at ? (
              <span className="pill positive">Published</span>
            ) : (
              <span className="pill outline">Never published</span>
            )}
            {p.has_unpublished_changes && <span className="pill warning">Draft has unpublished changes</span>}
          </div>
          <div className="muted" style={{ fontSize: 13 }}>
            {p.published_at ? (
              <>
                Last published <Time value={p.published_at} mode="datetime" />
              </>
            ) : (
              'Nothing is public yet.'
            )}{' '}
            · Draft saved <Time value={p.draft_updated_at} />
          </div>
        </div>
        <div className="row wrap">
          <a className="btn" href={`/status/${p.slug}`} target="_blank" rel="noreferrer">
            <Globe size={14} aria-hidden /> View public page
            <span className="visually-hidden"> (opens in a new tab)</span>
          </a>
          <ActionButton
            className="btn primary"
            reason={
              needs(role, 'owner') ??
              (!p.has_unpublished_changes && p.published_at
                ? 'The published page already matches the draft.'
                : undefined)
            }
            onClick={() => setConfirm(true)}
          >
            <Send size={14} aria-hidden /> Publish page
          </ActionButton>
        </div>
      </div>
      <ConfirmDialog
        open={confirm}
        title="Publish the status page?"
        confirmLabel="Publish to the public page"
        busy={publish.isPending}
        onCancel={() => setConfirm(false)}
        onConfirm={() =>
          publish.mutate(p.id, {
            onSuccess: () => {
              setConfirm(false)
              toast.success('Status page published. Customers see the new version on their next refresh.')
            },
            onError: (e) => toast.error(e),
          })
        }
      >
        <p>
          Anyone with the link to <span className="mono">/status/{p.slug}</span> will see:
        </p>
        <ul style={{ margin: '8px 0', paddingLeft: 18 }}>
          <li>Title “{p.title}”</li>
          <li>
            {included.length} component{included.length === 1 ? '' : 's'}:{' '}
            {included.map((c) => c.display_name).join(', ') || 'none'}
          </li>
          {changes.map((c) => (
            <li key={c}>{c}</li>
          ))}
        </ul>
        <p className="muted" style={{ fontSize: 13 }}>
          Incident updates are published one at a time from the Incidents tab and are not affected.
        </p>
      </ConfirmDialog>
    </>
  )
}

function describeChanges(d: StatusPageDetail): string[] {
  const out: string[] = []
  const p = d.page
  if (p.published_at && p.title !== p.published_title) out.push(`Title changes from “${p.published_title}”`)
  if (p.published_at && (p.intro ?? '') !== (p.published_intro ?? '')) out.push('Introduction text changes')
  for (const c of d.components) {
    if (c.draft_included && !c.published) out.push(`Adds ${c.display_name}`)
    else if (!c.draft_included && c.published) out.push(`Removes ${c.published_display_name ?? c.display_name}`)
    else if (
      c.draft_included &&
      c.published &&
      (c.display_name !== c.published_display_name || c.description !== c.published_description)
    )
      out.push(`Renames or re-describes ${c.display_name}`)
  }
  return out
}

type DraftComp = {
  service_id: string
  service_name: string
  included: boolean
  display_name: string
  description: string
}

function DraftEditor({ d }: { d: StatusPageDetail }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const reason = needs(role, 'engineer')
  const init = useMemo(
    () => ({
      title: d.page.title,
      intro: d.page.intro ?? '',
      comps: [...d.components]
        .sort((a, b) => a.position - b.position)
        .map<DraftComp>((c: PublicComponentConfig) => ({
          service_id: c.service_id,
          service_name: c.service_name,
          included: c.draft_included,
          display_name: c.display_name,
          description: c.description ?? '',
        })),
    }),
    [d],
  )
  const [form, setForm] = useState(init)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const dirty = JSON.stringify(form) !== JSON.stringify(init)
  const save = useWsMutation(mutations.updateDraft)

  const move = (i: number, dir: -1 | 1) => {
    const j = i + dir
    if (j < 0 || j >= form.comps.length) return
    const comps = [...form.comps]
    ;[comps[i], comps[j]] = [comps[j], comps[i]]
    setForm({ ...form, comps })
  }
  const setComp = (i: number, patch: Partial<DraftComp>) =>
    setForm({ ...form, comps: form.comps.map((c, j) => (j === i ? { ...c, ...patch } : c)) })

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setErrors({})
    save.mutate(
      {
        id: d.page.id,
        body: {
          title: form.title,
          intro: form.intro,
          components: form.comps.map((c, i) => ({
            service_id: c.service_id,
            included: c.included,
            display_name: c.display_name,
            description: c.description,
            position: i,
          })),
        },
      },
      {
        onSuccess: () => toast.success('Draft saved. Publish the page to make it public.'),
        onError: (err) => {
          if (err instanceof ApiError && Object.keys(err.fields).length) setErrors(err.fields)
          toast.error(err)
        },
      },
    )
  }

  return (
    <form onSubmit={submit} className="stack" aria-label="Status page draft">
      {reason && (
        <Banner tone="info" title="Read-only access">
          {reason}
        </Banner>
      )}
      <fieldset disabled={!!reason} className="stack" style={{ border: 0, padding: 0, margin: 0 }}>
        <Panel title="Page">
          <div className="stack">
            <Field label="Title" htmlFor="sp-title" error={errors.title}>
              <input
                id="sp-title"
                className="input"
                value={form.title}
                maxLength={120}
                onChange={(e) => setForm({ ...form, title: e.target.value })}
              />
            </Field>
            <Field
              label="Introduction"
              htmlFor="sp-intro"
              error={errors.intro}
              hint="One or two sentences for customers. Avoid internal names."
            >
              <textarea
                id="sp-intro"
                className="textarea"
                value={form.intro}
                maxLength={600}
                onChange={(e) => setForm({ ...form, intro: e.target.value })}
              />
            </Field>
          </div>
        </Panel>
        <Panel title="Components" meta="Each maps one internal service to a public name" flush>
          {errors.components && (
            <div className="error" role="alert" style={{ padding: '8px 16px' }}>
              {errors.components}
            </div>
          )}
          <ul className="comp-list">
            {form.comps.map((c, i) => (
              <li key={c.service_id} className={c.included ? '' : 'excluded'}>
                <label className="checkbox">
                  <input
                    type="checkbox"
                    checked={c.included}
                    onChange={(e) => setComp(i, { included: e.target.checked })}
                  />
                  <span className="visually-hidden">Show {c.service_name} on the status page</span>
                </label>
                <div className="stack" style={{ gap: 6, flex: 1, minWidth: 0 }}>
                  <div className="row" style={{ gap: 8 }}>
                    <input
                      className="input sm"
                      aria-label={`Public name for ${c.service_name}`}
                      value={c.display_name}
                      maxLength={80}
                      onChange={(e) => setComp(i, { display_name: e.target.value })}
                      style={{ flex: 1, minWidth: 0 }}
                    />
                    <span className="faint" style={{ fontSize: 12, whiteSpace: 'nowrap' }}>
                      from {c.service_name}
                    </span>
                  </div>
                  <input
                    className="input sm"
                    aria-label={`Public description for ${c.service_name}`}
                    value={c.description}
                    maxLength={200}
                    placeholder="Optional description"
                    onChange={(e) => setComp(i, { description: e.target.value })}
                  />
                </div>
                <div className="stack" style={{ gap: 2 }}>
                  <button
                    type="button"
                    className="btn ghost sm icon"
                    aria-label={`Move ${c.display_name} up`}
                    disabled={i === 0}
                    onClick={() => move(i, -1)}
                  >
                    <ArrowUp size={14} aria-hidden />
                  </button>
                  <button
                    type="button"
                    className="btn ghost sm icon"
                    aria-label={`Move ${c.display_name} down`}
                    disabled={i === form.comps.length - 1}
                    onClick={() => move(i, 1)}
                  >
                    <ArrowDown size={14} aria-hidden />
                  </button>
                </div>
              </li>
            ))}
          </ul>
        </Panel>
        <div className="row between">
          <span className="faint" style={{ fontSize: 12 }}>
            {dirty ? 'You have unsaved edits.' : 'All edits saved to the draft.'}
          </span>
          <div className="row">
            <button type="button" className="btn" disabled={!dirty || save.isPending} onClick={() => setForm(init)}>
              Discard edits
            </button>
            <button type="submit" className="btn primary" disabled={!dirty || save.isPending}>
              {save.isPending ? 'Saving…' : 'Save draft'}
            </button>
          </div>
        </div>
      </fieldset>
    </form>
  )
}

const statusOptions = ['investigating', 'identified', 'monitoring', 'resolved'] as const

function IncidentsEditor({ d }: { d: StatusPageDetail }) {
  const [params] = useSearchParams()
  const link = params.get('incident')
  const open = d.incidents.filter((i) => !i.resolved_at)
  const past = d.incidents.filter((i) => i.resolved_at)
  return (
    <div className="stack">
      <NewStatusIncident d={d} linkIncident={link} />
      {open.map((i) => (
        <StatusIncidentCard key={i.id} si={i} d={d} />
      ))}
      {past.length > 0 && (
        <details className="panel">
          <summary className="panel-head" style={{ cursor: 'pointer' }}>
            <h2>Resolved ({past.length})</h2>
          </summary>
          <div className="stack" style={{ padding: 12 }}>
            {past.map((i) => (
              <StatusIncidentCard key={i.id} si={i} d={d} />
            ))}
          </div>
        </details>
      )}
    </div>
  )
}

type NewIncidentForm = {
  title: string
  impact: string
  component_ids: string[]
  incident_id: string
  status: string
  body: string
}
const blankIncident: NewIncidentForm = {
  title: '',
  impact: 'minor',
  component_ids: [],
  incident_id: '',
  status: 'investigating',
  body: '',
}

function NewStatusIncident({ d, linkIncident }: { d: StatusPageDetail; linkIncident: string | null }) {
  const linked = useIncident(linkIncident ?? undefined)
  if (linkIncident && linked.isPending) return <SkeletonRows rows={2} label="Loading the linked incident" />
  // Prefill from the linked internal incident: its service's component and an impact matching its severity.
  const inc = linked.data?.incident
  const comp = inc ? d.components.find((c) => c.published && c.service_id === inc.service_id) : undefined
  const initial: NewIncidentForm = inc
    ? {
        ...blankIncident,
        incident_id: inc.id,
        component_ids: comp ? [comp.id] : [],
        impact: inc.severity === 'sev1' ? 'major' : 'minor',
      }
    : blankIncident
  return (
    <NewStatusIncidentForm
      key={inc?.id ?? 'none'}
      d={d}
      initial={initial}
      startOpen={!!linkIncident}
      linked={inc ?? null}
    />
  )
}

function NewStatusIncidentForm({
  d,
  initial,
  startOpen,
  linked,
}: {
  d: StatusPageDetail
  initial: NewIncidentForm
  startOpen: boolean
  linked: { id: string; number: number; title: string } | null
}) {
  const { role } = useWorkspace()
  const toast = useToast()
  const active = useIncidents({ status: 'active', page_size: 50 })
  const [open, setOpen] = useState(startOpen)
  const publishedComps = d.components.filter((c) => c.published)
  const [form, setForm] = useState<NewIncidentForm>(initial)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const create = useWsMutation(mutations.createStatusIncident)
  const reason = needs(role, 'engineer')

  if (!open)
    return (
      <div>
        <ActionButton className="btn" reason={reason} onClick={() => setOpen(true)}>
          <Plus size={14} aria-hidden /> New public incident
        </ActionButton>
      </div>
    )

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setErrors({})
    create.mutate(
      { pageId: d.page.id, body: { ...form, incident_id: form.incident_id || null } },
      {
        onSuccess: () => {
          toast.success('Public incident drafted. Review the preview, then publish its first update.')
          setOpen(false)
          setForm(blankIncident)
        },
        onError: (err) => {
          if (err instanceof ApiError && Object.keys(err.fields).length) setErrors(err.fields)
          else toast.error(err)
        },
      },
    )
  }

  return (
    <Panel title="New public incident" meta="Saved as a draft">
      <form className="stack" onSubmit={submit}>
        <Field
          label="Public title"
          htmlFor="ni-title"
          error={errors.title}
          hint="Describe customer impact, not internal causes."
        >
          <input
            id="ni-title"
            className="input"
            value={form.title}
            maxLength={120}
            placeholder="Checkout errors for some customers"
            onChange={(e) => setForm({ ...form, title: e.target.value })}
          />
        </Field>
        <div className="form-grid">
          <Field label="Impact" htmlFor="ni-impact" error={errors.impact}>
            <select
              id="ni-impact"
              className="select"
              value={form.impact}
              onChange={(e) => setForm({ ...form, impact: e.target.value })}
            >
              <option value="none">None</option>
              <option value="minor">Minor</option>
              <option value="major">Major</option>
              <option value="critical">Critical</option>
            </select>
          </Field>
          <Field label="Linked internal incident" htmlFor="ni-inc" hint="Private: used for your timeline only.">
            <select
              id="ni-inc"
              className="select"
              value={form.incident_id}
              onChange={(e) => setForm({ ...form, incident_id: e.target.value })}
            >
              <option value="">None</option>
              {active.data?.items.map((i) => (
                <option key={i.id} value={i.id}>
                  INC-{i.number} · {i.title}
                </option>
              ))}
              {linked && !active.data?.items.some((i) => i.id === linked.id) && (
                <option value={linked.id}>
                  INC-{linked.number} · {linked.title}
                </option>
              )}
            </select>
          </Field>
        </div>
        <fieldset className="field" style={{ border: 0, padding: 0, margin: 0 }}>
          <legend className="label" style={{ fontSize: 13, fontWeight: 500, marginBottom: 6 }}>
            Affected components
          </legend>
          <div className="row wrap">
            {publishedComps.length === 0 && (
              <span className="faint">Publish the page with at least one component first.</span>
            )}
            {publishedComps.map((c) => (
              <label key={c.id} className="checkbox" style={{ marginRight: 12 }}>
                <input
                  type="checkbox"
                  checked={form.component_ids.includes(c.id)}
                  onChange={(e) =>
                    setForm({
                      ...form,
                      component_ids: e.target.checked
                        ? [...form.component_ids, c.id]
                        : form.component_ids.filter((x) => x !== c.id),
                    })
                  }
                />
                {c.published_display_name ?? c.display_name}
              </label>
            ))}
          </div>
          {errors.component_ids && <div className="error">{errors.component_ids}</div>}
        </fieldset>
        <Field
          label="First update"
          htmlFor="ni-body"
          error={errors.body}
          hint="Public. Do not include hostnames, error messages or customer data."
        >
          <div className="row" style={{ alignItems: 'flex-start' }}>
            <select
              aria-label="Update status"
              className="select"
              value={form.status}
              onChange={(e) => setForm({ ...form, status: e.target.value })}
              style={{ width: 150 }}
            >
              {statusOptions.map((s) => (
                <option key={s} value={s}>
                  {s[0].toUpperCase() + s.slice(1)}
                </option>
              ))}
            </select>
            <textarea
              id="ni-body"
              className="textarea"
              style={{ flex: 1 }}
              value={form.body}
              maxLength={2000}
              onChange={(e) => setForm({ ...form, body: e.target.value })}
              placeholder="Some customers cannot complete payment. We are investigating."
            />
          </div>
        </Field>
        <div className="row" style={{ justifyContent: 'flex-end' }}>
          <button type="button" className="btn" onClick={() => setOpen(false)}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={create.isPending}>
            {create.isPending ? 'Saving…' : 'Save as draft'}
          </button>
        </div>
      </form>
    </Panel>
  )
}

function StatusIncidentCard({ si, d }: { si: StatusIncident; d: StatusPageDetail }) {
  const { ws, role } = useWorkspace()
  const toast = useToast()
  const [status, setStatus] = useState<string>(si.current_status === 'resolved' ? 'resolved' : si.current_status)
  const [body, setBody] = useState('')
  const [err, setErr] = useState<string | null>(null)
  const add = useWsMutation(mutations.addStatusUpdate)
  const reason = needs(role, 'engineer')
  const comps = d.components
    .filter((c) => si.component_ids.includes(c.id))
    .map((c) => c.published_display_name ?? c.display_name)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setErr(null)
    add.mutate(
      { sid: si.id, status, body },
      {
        onSuccess: () => {
          setBody('')
          toast.success('Update saved as a draft. Publish it when ready.')
        },
        onError: (e2) => {
          if (e2 instanceof ApiError && Object.keys(e2.fields).length) setErr(Object.values(e2.fields)[0])
          else toast.error(e2)
        },
      },
    )
  }
  return (
    <Panel
      title={si.title}
      meta={
        <span className="row" style={{ gap: 6 }}>
          <span className="pill outline">{si.impact} impact</span>
          {si.first_published_at ? (
            <span className="pill positive">Public</span>
          ) : (
            <span className="pill warning">Not yet public</span>
          )}
        </span>
      }
    >
      <div className="stack" style={{ gap: 12 }}>
        <div className="muted" style={{ fontSize: 13 }}>
          {comps.length ? `Affects ${comps.join(', ')}` : 'No components selected'}
          {si.incident_id && (
            <>
              {' · '}
              <Link to={`/w/${ws}/incidents/${si.incident_id}`}>linked incident</Link>
            </>
          )}
        </div>
        <ol className="sp-updates">
          {[...si.updates].reverse().map((u) => (
            <UpdateRow key={u.id} u={u} />
          ))}
        </ol>
        {!si.resolved_at && !reason && (
          <form
            onSubmit={submit}
            className="stack"
            style={{ gap: 8, borderTop: '1px solid var(--border)', paddingTop: 12 }}
          >
            <label htmlFor={`upd-${si.id}`} style={{ fontSize: 13, fontWeight: 500 }}>
              New update (public once published)
            </label>
            <div className="row" style={{ alignItems: 'flex-start' }}>
              <select
                aria-label="Update status"
                className="select"
                value={status}
                onChange={(e) => setStatus(e.target.value)}
                style={{ width: 150 }}
              >
                {statusOptions.map((s) => (
                  <option key={s} value={s}>
                    {s[0].toUpperCase() + s.slice(1)}
                  </option>
                ))}
              </select>
              <textarea
                id={`upd-${si.id}`}
                className="textarea"
                style={{ flex: 1 }}
                value={body}
                maxLength={2000}
                onChange={(e) => setBody(e.target.value)}
                aria-invalid={!!err || undefined}
                aria-describedby={err ? `upd-${si.id}-err` : undefined}
              />
            </div>
            {err && (
              <div className="error" id={`upd-${si.id}-err`} role="alert">
                {err}
              </div>
            )}
            <div className="row" style={{ justifyContent: 'flex-end' }}>
              <button className="btn" type="submit" disabled={!body.trim() || add.isPending}>
                Save draft update
              </button>
            </div>
          </form>
        )}
      </div>
    </Panel>
  )
}

function UpdateRow({ u }: { u: StatusUpdate }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [confirm, setConfirm] = useState<'publish' | 'delete' | null>(null)
  const publish = useWsMutation(mutations.publishStatusUpdate)
  const del = useWsMutation(mutations.deleteStatusUpdate)
  const reason = needs(role, 'engineer')
  const draft = u.state === 'draft'
  return (
    <li className={draft ? 'draft' : ''}>
      <div className="row between" style={{ gap: 8 }}>
        <span className="row" style={{ gap: 8 }}>
          <strong style={{ textTransform: 'capitalize', fontWeight: 600 }}>{u.status}</strong>
          {draft ? (
            <span className="pill warning">Draft</span>
          ) : (
            <span className="faint" style={{ fontSize: 12 }}>
              Published <Time value={u.published_at} mode="datetime" />
            </span>
          )}
        </span>
        {draft && !reason && (
          <span className="row" style={{ gap: 4 }}>
            <button className="btn ghost sm" onClick={() => setConfirm('delete')} aria-label="Delete draft update">
              <Trash2 size={14} aria-hidden />
            </button>
            <button className="btn primary sm" onClick={() => setConfirm('publish')}>
              <Send size={12} aria-hidden /> Publish
            </button>
          </span>
        )}
      </div>
      <p style={{ whiteSpace: 'pre-wrap', fontSize: 13, marginTop: 4 }}>{u.body}</p>
      <ConfirmDialog
        open={confirm === 'publish'}
        title="Publish this update?"
        confirmLabel="Publish update"
        busy={publish.isPending}
        onCancel={() => setConfirm(null)}
        onConfirm={() =>
          publish.mutate(u.id, {
            onSuccess: () => {
              setConfirm(null)
              toast.success(
                u.status === 'resolved'
                  ? 'Published. The public incident is now resolved.'
                  : 'Update published to the status page.',
              )
            },
            onError: (e) => toast.error(e),
          })
        }
      >
        <p>This text becomes public immediately and cannot be unpublished:</p>
        <blockquote
          style={{
            margin: '8px 0',
            padding: '8px 12px',
            borderLeft: '3px solid var(--border-strong)',
            whiteSpace: 'pre-wrap',
          }}
        >
          {u.body}
        </blockquote>
        {u.status === 'resolved' && <p>Publishing a “resolved” update closes the public incident.</p>}
      </ConfirmDialog>
      <ConfirmDialog
        open={confirm === 'delete'}
        title="Delete this draft update?"
        tone="danger"
        confirmLabel="Delete draft"
        busy={del.isPending}
        onCancel={() => setConfirm(null)}
        onConfirm={() => del.mutate(u.id, { onSuccess: () => setConfirm(null), onError: (e) => toast.error(e) })}
      >
        The draft was never public. This cannot be undone.
      </ConfirmDialog>
    </li>
  )
}

function Preview({ id }: { id: string }) {
  const q = useStatusPreview(id)
  return (
    <section
      className="stack"
      aria-label="Draft preview"
      style={{ gap: 8, position: 'sticky', top: 72, alignSelf: 'start' }}
    >
      <div className="row between">
        <h2 className="row" style={{ gap: 6, fontSize: 14 }}>
          <Eye size={14} aria-hidden /> Draft preview
        </h2>
        <span className="faint" style={{ fontSize: 12 }}>
          Uses the public payload; draft items are marked
        </span>
      </div>
      <div className="preview-frame theme-public">
        {q.data ? (
          <PublicStatusView page={q.data} embedded />
        ) : q.isError ? (
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        ) : (
          <SkeletonRows rows={6} />
        )}
      </div>
    </section>
  )
}
