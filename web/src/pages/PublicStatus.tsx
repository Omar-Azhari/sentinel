import { useEffect } from 'react'
import { useParams } from 'react-router'
import { usePublicStatus } from '../api/hooks'
import { ApiError } from '../api/client'
import { PublicStatusView } from '../components/PublicStatusView'

export function PublicStatusPage() {
  const { slug = '' } = useParams()
  const q = usePublicStatus(slug)
  useEffect(() => {
    document.title = q.data ? q.data.title : 'Status'
    document.documentElement.style.colorScheme = 'light'
    return () => {
      document.documentElement.style.colorScheme = ''
    }
  }, [q.data])
  return (
    <div className="theme-public">
      <main>
        {q.data ? (
          <PublicStatusView page={q.data} />
        ) : q.isError ? (
          <div className="pub">
            <h1>
              {q.error instanceof ApiError && q.error.status === 404
                ? 'Status page not found'
                : 'Status is temporarily unavailable'}
            </h1>
            <p className="muted">
              {q.error instanceof ApiError && q.error.status === 404
                ? 'There is no published status page at this address.'
                : 'We could not load the current status. This page retries automatically.'}
            </p>
          </div>
        ) : (
          <div className="pub" role="status" aria-label="Loading status">
            <div className="skeleton" style={{ height: 32, width: 240 }} />
            <div className="skeleton" style={{ height: 64 }} />
            <div className="skeleton" style={{ height: 280 }} />
          </div>
        )}
      </main>
    </div>
  )
}
