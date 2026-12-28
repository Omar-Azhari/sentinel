import type { MonitorStatus, Severity } from '../api/types'

const glyphs: Record<string, string> = { up: '●', degraded: '◆', down: '■', paused: '○', unknown: '◌' }
export const statusLabels: Record<string, string> = {
  up: 'Up',
  degraded: 'Degraded',
  down: 'Down',
  paused: 'Paused',
  unknown: 'No data',
}

/** StatusBadge shows status by glyph shape and text, never colour alone. */
export function StatusBadge({ status, label }: { status: MonitorStatus | string; label?: string }) {
  const s = glyphs[status] ? status : 'unknown'
  return (
    <span className={`status ${s}`}>
      <span className="glyph" aria-hidden>
        {glyphs[s]}
      </span>
      <span className="label">{label ?? statusLabels[s]}</span>
    </span>
  )
}

export const severityLabels: Record<Severity, string> = { sev1: 'SEV1', sev2: 'SEV2', sev3: 'SEV3' }
export const severityHelp: Record<Severity, string> = {
  sev1: 'SEV1: customer-facing outage of a tier-1 service',
  sev2: 'SEV2: partial outage or tier-2 service down',
  sev3: 'SEV3: minor or internal impact',
}

export function SeverityPill({ severity }: { severity: Severity }) {
  return (
    <span className={`pill ${severity}`} title={severityHelp[severity]}>
      {severityLabels[severity]}
    </span>
  )
}

export function IncidentState({ status, recovery }: { status: string; recovery?: string }) {
  if (status === 'resolved') return <span className="pill positive">Resolved</span>
  if (recovery === 'recovering')
    return (
      <span className="pill info" title="Checks are passing again; waiting for the recovery threshold">
        Recovering
      </span>
    )
  if (status === 'acknowledged') return <span className="pill warning">Acknowledged</span>
  return <span className="pill danger">Open · unacknowledged</span>
}

export function OutcomeBadge({ outcome }: { outcome: string }) {
  return <StatusBadge status={outcome} />
}
