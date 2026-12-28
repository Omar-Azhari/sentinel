import { createContext, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Link, NavLink, Outlet, useLocation, useNavigate, useParams } from 'react-router'
import {
  Activity,
  BellRing,
  ChevronsUpDown,
  Globe,
  LayoutDashboard,
  LogOut,
  Menu,
  Settings,
  Siren,
  X,
} from 'lucide-react'
import { useIncidents, useWorkspaceInfo } from '../api/hooks'
import { liveLabels, LiveProvider, useLive } from '../lib/live'
import { roleLabel, useSession } from '../lib/session'
import { FreshnessProvider, periodLabels, useFreshness, useNow, usePeriod, WorkspaceProvider } from '../lib/workspace'
import { relative } from '../lib/format'
import type { Membership, Window } from '../api/types'
import { Banner, Segmented } from './ui'
import { NotFound } from '../pages/NotFound'

export function Logo({ size = 20 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="6" fill="var(--surface-3)" />
      <path
        d="M7 17h4.5l2.5-6 3.2 11 2.6-5H25"
        fill="none"
        stroke="var(--accent)"
        strokeWidth="2.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  )
}

type HeaderInfo = { title: string; crumbs?: { label: string; to: string }[] }
const HeaderContext = createContext<(h: HeaderInfo) => void>(() => {})

/** usePageTitle sets the header context line and the document title. */
export function usePageTitle(title: string, crumbs?: { label: string; to: string }[]) {
  const set = useContext(HeaderContext)
  const key = JSON.stringify(crumbs ?? [])
  useEffect(() => {
    set({ title, crumbs: JSON.parse(key) })
    document.title = `${title} · Sentinel`
  }, [title, key, set])
}

/** Workspace layout: guards membership, loads workspace info, opens the live stream. */
export function WorkspaceLayout() {
  const { ws = '' } = useParams()
  const { state } = useSession()
  const membership =
    state.status === 'authed' ? state.session.memberships.find((m) => m.workspace_slug === ws) : undefined
  const info = useWorkspaceInfo(ws, !!membership)
  if (state.status !== 'authed') return null
  if (!membership) return <NotFound message="This workspace does not exist or you are not a member of it." />
  return (
    <WorkspaceProvider ws={ws} role={membership.role} info={info.data}>
      <LiveProvider ws={ws} key={ws}>
        <FreshnessProvider>
          <Shell memberships={state.session.memberships} current={membership} />
        </FreshnessProvider>
      </LiveProvider>
    </WorkspaceProvider>
  )
}

function Shell({ memberships, current }: { memberships: Membership[]; current: Membership }) {
  const [header, setHeader] = useState<HeaderInfo>({ title: '' })
  const location = useLocation()
  // The mobile nav belongs to the path it was opened on, so navigating closes it.
  const [navPath, setNavPath] = useState<string | null>(null)
  const navOpen = navPath === location.pathname
  const setNavOpen = (open: boolean) => setNavPath(open ? location.pathname : null)

  // Escape closes the mobile navigation drawer.
  useEffect(() => {
    if (!navOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setNavPath(null)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [navOpen])

  return (
    <HeaderContext.Provider value={setHeader}>
      <a href="#main" className="skip-link">
        Skip to content
      </a>
      <div className="shell">
        <Sidebar memberships={memberships} current={current} open={navOpen} onClose={() => setNavOpen(false)} />
        {navOpen && <div className="scrim" onClick={() => setNavOpen(false)} aria-hidden />}
        <div className="main">
          <Header header={header} onMenu={() => setNavOpen(true)} />
          <SystemBanners />
          <main id="main" tabIndex={-1} style={{ outline: 'none' }}>
            <Outlet />
          </main>
        </div>
      </div>
    </HeaderContext.Provider>
  )
}

function Sidebar({
  memberships,
  current,
  open,
  onClose,
}: {
  memberships: Membership[]
  current: Membership
  open: boolean
  onClose: () => void
}) {
  const ws = current.workspace_slug
  const { state, logout } = useSession()
  const active = useIncidents({ status: 'active', page_size: 1 })
  const activeCount = active.data?.total ?? 0
  const nav = [
    { to: `/w/${ws}`, label: 'Overview', icon: LayoutDashboard, end: true },
    { to: `/w/${ws}/monitors`, label: 'Monitors', icon: Activity },
    { to: `/w/${ws}/incidents`, label: 'Incidents', icon: Siren, count: activeCount },
    { to: `/w/${ws}/status-pages`, label: 'Status pages', icon: Globe },
    { to: `/w/${ws}/alerts`, label: 'Alert rules', icon: BellRing },
    { to: `/w/${ws}/settings`, label: 'Settings', icon: Settings },
  ]
  return (
    <aside className="sidebar" data-open={open} aria-label="Primary">
      <div className="row between">
        <Link to={`/w/${ws}`} className="brand" style={{ textDecoration: 'none' }}>
          <Logo /> Sentinel
        </Link>
        <button className="btn ghost icon mobile-nav-toggle" onClick={onClose} aria-label="Close navigation">
          <X size={16} aria-hidden />
        </button>
      </div>
      <WorkspaceSwitcher memberships={memberships} current={current} />
      <nav className="nav" aria-label="Workspace">
        {nav.map((n) => (
          <NavLink key={n.to} to={n.to} end={n.end}>
            <n.icon size={16} aria-hidden />
            {n.label}
            {n.count ? (
              <span className="count" aria-label={`${n.count} active`}>
                {n.count}
              </span>
            ) : null}
          </NavLink>
        ))}
      </nav>
      <div className="sidebar-foot">
        {state.status === 'authed' && (
          <div className="user">
            <div style={{ minWidth: 0 }}>
              <div style={{ fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                {state.session.user.name}
              </div>
              <div className="muted" style={{ fontSize: 12 }}>
                {roleLabel[current.role]}
              </div>
            </div>
            <button className="btn ghost icon" onClick={() => void logout()} aria-label="Sign out" title="Sign out">
              <LogOut size={16} aria-hidden />
            </button>
          </div>
        )}
        {state.status === 'authed' && state.session.demo_mode && (
          <div className="faint" style={{ fontSize: 12 }}>
            Demo workspace · synthetic data
          </div>
        )}
      </div>
    </aside>
  )
}

function WorkspaceSwitcher({ memberships, current }: { memberships: Membership[]; current: Membership }) {
  const [open, setOpen] = useState(false)
  const nav = useNavigate()
  const ref = useRef<HTMLDivElement>(null)
  const first = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (!open) return
    first.current?.focus()
    const close = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', close)
    return () => document.removeEventListener('mousedown', close)
  }, [open])
  return (
    <div ref={ref} style={{ position: 'relative' }}>
      <button
        className="ws-switcher"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
        aria-label={`Workspace: ${current.workspace_name}. Switch workspace`}
      >
        <span style={{ minWidth: 0 }}>
          <span className="ws-name" style={{ display: 'block' }}>
            {current.workspace_name}
          </span>
          <span className="ws-role">{roleLabel[current.role]}</span>
        </span>
        <ChevronsUpDown size={14} aria-hidden />
      </button>
      {open && (
        <div
          className="menu"
          role="menu"
          style={{ top: 'calc(100% + 4px)', left: 0, right: 0 }}
          onKeyDown={(e) => {
            if (e.key === 'Escape') setOpen(false)
            if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
              e.preventDefault()
              const items = [...(ref.current?.querySelectorAll<HTMLButtonElement>('[role=menuitemradio]') ?? [])]
              const i = items.indexOf(document.activeElement as HTMLButtonElement)
              items[(i + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]?.focus()
            }
          }}
        >
          {memberships.map((m, i) => (
            <button
              key={m.workspace_id}
              ref={i === 0 ? first : undefined}
              role="menuitemradio"
              aria-checked={m.workspace_slug === current.workspace_slug}
              onClick={() => {
                setOpen(false)
                nav(`/w/${m.workspace_slug}`)
              }}
            >
              <span style={{ flex: 1 }}>{m.workspace_name}</span>
              <span className="muted" style={{ fontSize: 12 }}>
                {roleLabel[m.role]}
              </span>
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

function Header({ header, onMenu }: { header: HeaderInfo; onMenu: () => void }) {
  const { updatedAt, usesPeriod } = useFreshness()
  const [period, setPeriod] = usePeriod()
  const live = useLive()
  const now = useNow(5000)
  const options = useMemo(
    () => (['1h', '24h', '7d'] as Window[]).map((w) => ({ value: w, label: w, title: periodLabels[w] })),
    [],
  )
  return (
    <header className="header">
      <button className="btn ghost icon mobile-nav-toggle" onClick={onMenu} aria-label="Open navigation">
        <Menu size={18} aria-hidden />
      </button>
      <div className="context">
        {header.crumbs && header.crumbs.length > 0 && (
          <nav className="crumbs" aria-label="Breadcrumb">
            {header.crumbs.map((c) => (
              <span key={c.to} className="row" style={{ gap: 8 }}>
                <Link to={c.to}>{c.label}</Link>
                <span aria-hidden>/</span>
              </span>
            ))}
          </nav>
        )}
        <h1>{header.title}</h1>
      </div>
      <div className="spacer" />
      {usesPeriod && <Segmented label="Time window" value={period} options={options} onChange={setPeriod} />}
      <div className={`freshness ${live.state}`} title={liveTitle(live.state)}>
        <span className="dot" aria-hidden />
        <span>
          {liveLabels[live.state]}
          <span className="hide-sm">{updatedAt ? ` · updated ${relative(new Date(updatedAt), now)}` : ''}</span>
        </span>
        {(live.state === 'polling' || live.state === 'offline') && (
          <button className="btn ghost sm" onClick={live.reconnect}>
            Reconnect
          </button>
        )}
      </div>
    </header>
  )
}

function liveTitle(s: string): string {
  switch (s) {
    case 'live':
      return 'Connected to the live event stream. Views refresh when checks and incidents change.'
    case 'polling':
      return 'The live stream is unavailable, so views refresh every 15 seconds. Sentinel retries the stream every minute.'
    case 'reconnecting':
      return 'The live stream dropped. Reconnecting; missed events are replayed on reconnect.'
    case 'offline':
      return 'Your browser is offline. Data on screen may be out of date.'
    default:
      return 'Connecting to the live event stream.'
  }
}

/** SystemBanners shows workspace-wide state that changes how to read every view. */
function SystemBanners() {
  const live = useLive()
  if (live.state === 'offline') {
    return (
      <div style={{ padding: '16px 24px 0' }}>
        <Banner tone="warning" title="You are offline">
          Figures on screen are from your last connection and may be stale. Sentinel reconnects automatically.
        </Banner>
      </div>
    )
  }
  return null
}

export function PageWrap({ children }: { children: ReactNode }) {
  return <div className="page">{children}</div>
}
