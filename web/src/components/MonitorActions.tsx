import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { Pause, Play, RefreshCw, Trash2 } from 'lucide-react'
import { mutations, useRun, useWsMutation } from '../api/hooks'
import type { Monitor } from '../api/types'
import { needs } from '../lib/session'
import { useToast } from '../lib/toast'
import { useWorkspace } from '../lib/workspace'
import { errorLabel, ms, regionLabel } from '../lib/format'
import { ActionButton, ConfirmDialog } from './ui'
import { StatusBadge } from './Status'

/** RunNowButton queues a manual check and follows it until it finishes. */
export function RunNowButton({ monitor, size = '' }: { monitor: Monitor; size?: '' | 'sm' }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [runId, setRunId] = useState<string | null>(null)
  const run = useWsMutation(mutations.runNow)
  const followed = useRun(runId)
  const status = followed.data?.run.status
  const finished = status === 'completed' || status === 'failed' || status === 'abandoned'
  const reported = useRef<string | null>(null)

  useEffect(() => {
    // Report each manual run once, when it reaches a final state.
    if (!runId || !followed.data || reported.current === runId) return
    const { run: r, result } = followed.data
    if (r.status === 'completed' && result) {
      reported.current = runId
      toast.success(
        `Manual check from ${regionLabel(r.region)}: ${result.outcome === 'down' ? `failed (${errorLabel(result.error_category)})` : `${result.outcome}, ${ms(result.latency_ms)}`}. Manual checks never change status or incidents.`,
      )
    } else if (r.status === 'failed' || r.status === 'abandoned') {
      reported.current = runId
      toast.error(new Error(r.last_error ?? 'The manual check did not run.'))
    }
  }, [followed.data, runId, toast])

  const busy = run.isPending || (!!runId && !finished)
  const reason = needs(role, 'engineer') ?? (!monitor.enabled ? 'Resume the monitor to run checks.' : undefined)
  return (
    <ActionButton
      className={`btn ${size}`}
      reason={reason}
      disabled={busy}
      onClick={() =>
        run.mutate(monitor.id, {
          onSuccess: (r) => setRunId(r.id),
          onError: (e) => toast.error(e),
        })
      }
    >
      <RefreshCw size={14} aria-hidden className={busy ? 'spin' : undefined} />
      {busy ? (status === 'running' ? 'Checking…' : 'Queued…') : 'Run check now'}
    </ActionButton>
  )
}

export function PauseResumeButton({ monitor, size = '' }: { monitor: Monitor; size?: '' | 'sm' }) {
  const { role } = useWorkspace()
  const toast = useToast()
  const [confirm, setConfirm] = useState(false)
  const m = useWsMutation(mutations.bulkMonitors)
  const pausing = monitor.enabled
  const go = () =>
    m.mutate(
      { ids: [monitor.id], action: pausing ? 'pause' : 'resume' },
      {
        onSuccess: () => {
          setConfirm(false)
          toast.success(
            pausing ? `${monitor.name} paused. Paused time is excluded from availability.` : `${monitor.name} resumed.`,
          )
        },
        onError: (e) => toast.error(e),
      },
    )
  return (
    <>
      <ActionButton
        className={`btn ${size}`}
        reason={needs(role, 'engineer')}
        onClick={() => (pausing ? setConfirm(true) : go())}
        disabled={m.isPending}
      >
        {pausing ? <Pause size={14} aria-hidden /> : <Play size={14} aria-hidden />}
        {pausing ? 'Pause' : 'Resume'}
      </ActionButton>
      <ConfirmDialog
        open={confirm}
        title={`Pause ${monitor.name}?`}
        confirmLabel="Pause monitor"
        busy={m.isPending}
        onCancel={() => setConfirm(false)}
        onConfirm={go}
      >
        No checks run while it is paused, so Sentinel cannot detect or open incidents for this endpoint. An open
        incident stays open until you resolve it.
      </ConfirmDialog>
    </>
  )
}

export function DeleteMonitorButton({ monitor }: { monitor: Monitor }) {
  const { role, ws } = useWorkspace()
  const toast = useToast()
  const nav = useNavigate()
  const [open, setOpen] = useState(false)
  const m = useWsMutation(mutations.deleteMonitor)
  return (
    <>
      <ActionButton className="btn danger" reason={needs(role, 'owner')} onClick={() => setOpen(true)}>
        <Trash2 size={14} aria-hidden /> Delete
      </ActionButton>
      <ConfirmDialog
        open={open}
        title={`Delete ${monitor.name}?`}
        tone="danger"
        confirmLabel="Delete monitor"
        requireText={monitor.name}
        busy={m.isPending}
        onCancel={() => setOpen(false)}
        onConfirm={() =>
          m.mutate(monitor.id, {
            onSuccess: () => {
              setOpen(false)
              toast.success(`${monitor.name} deleted.`)
              nav(`/w/${ws}/monitors`)
            },
            onError: (e) => toast.error(e),
          })
        }
      >
        Checks stop immediately and any open incident for this monitor is resolved. Its check history is removed and
        this cannot be undone.
      </ConfirmDialog>
    </>
  )
}

export function RegionStates({
  regions,
}: {
  regions: {
    region: string
    status: string
    consecutive_failures: number
    consecutive_successes: number
    last_checked_at: string | null
  }[]
}) {
  return (
    <table className="data">
      <thead>
        <tr>
          <th scope="col">Region</th>
          <th scope="col">Status</th>
          <th scope="col" className="num">
            Streak
          </th>
        </tr>
      </thead>
      <tbody>
        {regions.map((r) => (
          <tr key={r.region}>
            <td>
              {regionLabel(r.region)} <span className="faint mono">{r.region}</span>
            </td>
            <td>
              <StatusBadge status={r.status} />
            </td>
            <td className="num">
              {r.consecutive_failures > 0
                ? `${r.consecutive_failures} failed`
                : r.consecutive_successes > 0
                  ? `${r.consecutive_successes} passed`
                  : '—'}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
