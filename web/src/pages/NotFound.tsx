import { Link } from 'react-router'

export function NotFound({ message }: { message?: string }) {
  return (
    <div className="page" style={{ maxWidth: 640 }}>
      <div className="empty">
        <h3>Page not found</h3>
        <div>{message ?? 'There is nothing at this address. It may have been deleted, or the link is wrong.'}</div>
        <div className="actions">
          <Link className="btn" to="/">
            Go to your workspace
          </Link>
        </div>
      </div>
    </div>
  )
}
