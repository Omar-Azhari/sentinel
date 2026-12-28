import { BrowserRouter, Navigate, Route, Routes, useLocation } from 'react-router'
import { SessionProvider, useSession } from './lib/session'
import { ToastProvider } from './lib/toast'
import { WorkspaceLayout } from './components/Shell'
import { LoginPage } from './pages/Login'
import { OverviewPage } from './pages/Overview'
import { MonitorsPage } from './pages/Monitors'
import { MonitorDetailPage } from './pages/MonitorDetail'
import { MonitorFormPage } from './pages/MonitorForm'
import { IncidentsPage } from './pages/Incidents'
import { IncidentDetailPage } from './pages/IncidentDetail'
import { StatusPageEditor, StatusPagesPage } from './pages/StatusPages'
import { AlertsPage } from './pages/Alerts'
import { SettingsPage } from './pages/Settings'
import { PublicStatusPage } from './pages/PublicStatus'
import { NotFound } from './pages/NotFound'
import type { ReactNode } from 'react'

function RequireAuth({ children }: { children: ReactNode }) {
  const { state } = useSession()
  const loc = useLocation()
  if (state.status === 'loading') {
    return (
      <div className="page" role="status" aria-label="Loading">
        <span className="visually-hidden">Loading…</span>
      </div>
    )
  }
  if (state.status === 'anon') {
    const next = loc.pathname + loc.search
    return <Navigate to={`/login${next && next !== '/' ? `?next=${encodeURIComponent(next)}` : ''}`} replace />
  }
  return <>{children}</>
}

function Home() {
  const { state } = useSession()
  if (state.status !== 'authed') return null
  const first = state.session.memberships[0]
  if (!first)
    return <NotFound message="Your account is not a member of any workspace yet. Ask a workspace owner to add you." />
  return <Navigate to={`/w/${first.workspace_slug}`} replace />
}

export function App() {
  return (
    <BrowserRouter>
      <SessionProvider>
        <ToastProvider>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/status/:slug" element={<PublicStatusPage />} />
            <Route
              path="/"
              element={
                <RequireAuth>
                  <Home />
                </RequireAuth>
              }
            />
            <Route
              path="/w/:ws"
              element={
                <RequireAuth>
                  <WorkspaceLayout />
                </RequireAuth>
              }
            >
              <Route index element={<OverviewPage />} />
              <Route path="monitors" element={<MonitorsPage />} />
              <Route path="monitors/new" element={<MonitorFormPage />} />
              <Route path="monitors/:id" element={<MonitorDetailPage />} />
              <Route path="monitors/:id/edit" element={<MonitorFormPage />} />
              <Route path="incidents" element={<IncidentsPage />} />
              <Route path="incidents/:id" element={<IncidentDetailPage />} />
              <Route path="status-pages" element={<StatusPagesPage />} />
              <Route path="status-pages/:id" element={<StatusPageEditor />} />
              <Route path="alerts" element={<AlertsPage />} />
              <Route path="settings" element={<SettingsPage />} />
              <Route path="*" element={<NotFound />} />
            </Route>
            <Route path="*" element={<NotFound />} />
          </Routes>
        </ToastProvider>
      </SessionProvider>
    </BrowserRouter>
  )
}
