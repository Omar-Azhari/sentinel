import type { PublicIncident, PublicPage } from '../api/types'
import { fmtDate, fmtDateTime, fmtFull, pct, tzAbbr } from '../lib/format'

export const publicStateLabels: Record<string, string> = {
  operational: 'Operational',
  degraded_performance: 'Degraded performance',
  partial_outage: 'Partial outage',
  major_outage: 'Major outage',
  no_data: 'No recent data',
}
const glyph: Record<string, string> = {
  operational: '●',
  degraded_performance: '◆',
  partial_outage: '◆',
  major_outage: '■',
  no_data: '◌',
}
const overallText: Record<string, string> = {
  operational: 'All systems operational',
  degraded_performance: 'Some systems are slower than usual',
  partial_outage: 'Some systems are having problems',
  major_outage: 'Major outage in progress',
  no_data: 'Status data is temporarily unavailable',
}
const impactLabel: Record<string, string> = {
  none: 'No impact',
  minor: 'Minor impact',
  major: 'Major impact',
  critical: 'Critical impact',
}

/**
 * PublicStatusView renders the public payload. It is fed only by the public
 * endpoint (or the owner preview of the same payload), which never contains
 * monitor names, URLs, error details or internal notes.
 */
export function PublicStatusView({ page, embedded }: { page: PublicPage; embedded?: boolean }) {
  // Customers read times in their own zone; fall back to the page's zone.
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || page.timezone || 'UTC'
  return (
    <div className={`pub ${embedded ? 'embedded' : ''}`}>
      <header className="pub-head">
        <div className="stack" style={{ gap: 6 }}>
          <h1>{page.title}</h1>
          {page.intro && (
            <p className="muted" style={{ maxWidth: '60ch' }}>
              {page.intro}
            </p>
          )}
        </div>
      </header>
      <div className={`pub-overall ${page.overall}`} role="status">
        <span className="glyph" aria-hidden>
          {glyph[page.overall] ?? '◌'}
        </span>
        {overallText[page.overall] ?? page.overall}
      </div>

      {page.active_incidents.length > 0 && (
        <section aria-labelledby="pub-active" className="stack" style={{ gap: 12 }}>
          <h2 id="pub-active">Current incidents</h2>
          <div className="pub-card">
            {page.active_incidents.map((i) => (
              <IncidentBlock key={i.id} inc={i} tz={tz} />
            ))}
          </div>
        </section>
      )}

      <section aria-labelledby="pub-components" className="stack" style={{ gap: 12 }}>
        <div className="row between">
          <h2 id="pub-components">Systems</h2>
          <span className="faint" style={{ fontSize: 12 }}>
            Daily availability, last {page.components[0]?.days.length ?? 90} days
          </span>
        </div>
        <div className="pub-card">
          {page.components.length === 0 ? (
            <div className="pub-comp muted">No systems are listed on this page yet.</div>
          ) : (
            page.components.map((c) => {
              const withData = c.days.filter((d) => d.availability !== null)
              const avg = withData.length
                ? withData.reduce((a, d) => a + (d.availability ?? 0), 0) / withData.length
                : null
              return (
                <div className="pub-comp" key={c.id}>
                  <div className="row-top">
                    <div className="stack" style={{ gap: 2 }}>
                      <span className="name">{c.name}</span>
                      {c.description && <span className="desc">{c.description}</span>}
                    </div>
                    <span className={`pub-state ${c.status}`}>
                      <span aria-hidden>{glyph[c.status]}</span> {publicStateLabels[c.status] ?? c.status}
                    </span>
                  </div>
                  <div className="pub-days" role="list" aria-label={`${c.name} daily availability`}>
                    {c.days.map((d) => {
                      const cls =
                        d.availability === null
                          ? 'none'
                          : d.availability < 99
                            ? 'major'
                            : d.availability < 99.9 || d.has_incident
                              ? 'minor'
                              : ''
                      const label = `${fmtDate(d.date + 'T12:00:00Z', 'UTC')}: ${d.availability === null ? 'no data' : `${pct(d.availability, 2)} available`}${d.has_incident ? ', incident reported' : ''}`
                      return (
                        <span key={d.date} role="listitem" className={`day ${cls}`} title={label} aria-label={label} />
                      )
                    })}
                  </div>
                  <div className="pub-axis" aria-hidden>
                    <span>{c.days.length} days ago</span>
                    <span>{avg === null ? 'No data' : `${pct(avg, 2)} average over days with data`}</span>
                    <span>Today</span>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </section>

      <section aria-labelledby="pub-past" className="stack" style={{ gap: 12 }}>
        <h2 id="pub-past">Past incidents</h2>
        <div className="pub-card">
          {page.past_incidents.length === 0 ? (
            <div className="pub-comp muted">No incidents reported in this period.</div>
          ) : (
            page.past_incidents.map((i) => <IncidentBlock key={i.id} inc={i} tz={tz} />)
          )}
        </div>
      </section>

      <footer className="pub-foot">
        <span>
          Times in {tz.replace('_', ' ')} ({tzAbbr(tz)}). Last updated {fmtFull(page.generated_at, tz)}.
        </span>
        <span>Powered by Sentinel</span>
      </footer>
    </div>
  )
}

function IncidentBlock({ inc, tz }: { inc: PublicIncident; tz: string }) {
  return (
    <article className="pub-inc" aria-label={inc.title}>
      <div className="stack" style={{ gap: 4 }}>
        <h3>{inc.title}</h3>
        <div className="muted" style={{ fontSize: 13 }}>
          {impactLabel[inc.impact] ?? inc.impact}
          {inc.components.length > 0 && <> · Affects {inc.components.join(', ')}</>}
          {inc.started_at && <> · Began {fmtDateTime(inc.started_at, tz)}</>}
          {inc.resolved_at && <> · Resolved {fmtDateTime(inc.resolved_at, tz)}</>}
        </div>
      </div>
      <ol className="pub-updates">
        {inc.updates.map((u, i) => (
          <li key={i}>
            <span>
              <span className="st">{u.status}</span>
              {u.draft ? <span className="draft-tag"> · draft</span> : null}
              <span className="when">{u.published_at ? fmtDateTime(u.published_at, tz) : 'not published'}</span>
            </span>
            <span style={{ whiteSpace: 'pre-wrap' }}>{u.body}</span>
          </li>
        ))}
      </ol>
    </article>
  )
}
