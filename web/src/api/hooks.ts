import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, qs } from './client'
import type {
  Alerting,
  AuditEntry,
  CheckResult,
  DemoTarget,
  IncidentActionResult,
  IncidentDetail,
  IncidentPage,
  IncidentSummary,
  Member,
  MonitorDetail,
  MonitorInput,
  MonitorPage,
  MonitorStats,
  Notification,
  Overview,
  PublicPage,
  Run,
  Service,
  StatusPage,
  StatusPageDetail,
  SystemStatus,
  Window,
  WorkspaceEvent,
  WorkspaceInfo,
} from './types'
import { useWorkspace } from '../lib/workspace'

const base = (ws: string) => `/api/w/${encodeURIComponent(ws)}`

export function useWorkspaceInfo(ws: string, enabled = true) {
  return useQuery({
    queryKey: ['w', ws, 'info'],
    queryFn: ({ signal }) => api.get<WorkspaceInfo>(base(ws), signal),
    enabled,
    staleTime: 60_000,
  })
}

export function useOverview(window: Window) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'overview', window],
    queryFn: ({ signal }) => api.get<Overview>(`${base(ws)}/overview${qs({ window })}`, signal),
    placeholderData: keepPreviousData,
  })
}

export function useServices() {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'services'],
    queryFn: ({ signal }) => api.get<{ items: Service[] }>(`${base(ws)}/services`, signal),
    staleTime: 60_000,
  })
}

export type MonitorQuery = {
  q?: string
  status?: string
  service?: string
  sort?: string
  dir?: string
  page?: number
  page_size?: number
}

export function useMonitors(params: MonitorQuery) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'monitors', params],
    queryFn: ({ signal }) => api.get<MonitorPage>(`${base(ws)}/monitors${qs(params)}`, signal),
    placeholderData: keepPreviousData,
  })
}

export function useMonitor(id: string | undefined) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'monitor', id],
    queryFn: ({ signal }) => api.get<MonitorDetail>(`${base(ws)}/monitors/${id}`, signal),
    enabled: !!id,
  })
}

export function useMonitorStats(id: string | undefined, window: Window) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'monitor', id, 'stats', window],
    queryFn: ({ signal }) => api.get<MonitorStats>(`${base(ws)}/monitors/${id}/stats${qs({ window })}`, signal),
    enabled: !!id,
    placeholderData: keepPreviousData,
  })
}

export type CheckQuery = { outcome?: string; region?: string; trigger?: string; before?: string; limit?: number }

export function useChecks(id: string | undefined, params: CheckQuery) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'monitor', id, 'checks', params],
    queryFn: ({ signal }) =>
      api.get<{ items: CheckResult[]; next_before: string | null }>(
        `${base(ws)}/monitors/${id}/checks${qs(params)}`,
        signal,
      ),
    enabled: !!id,
    placeholderData: keepPreviousData,
  })
}

export function useRun(runId: string | null) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'run', runId],
    queryFn: ({ signal }) => api.get<{ run: Run; result: CheckResult | null }>(`${base(ws)}/runs/${runId}`, signal),
    enabled: !!runId,
    refetchInterval: (q) => {
      const st = q.state.data?.run.status
      return st === 'completed' || st === 'failed' || st === 'abandoned' ? false : 1000
    },
  })
}

export type IncidentQuery = {
  status?: string
  severity?: string
  service?: string
  monitor?: string
  page?: number
  page_size?: number
}

export function useIncidents(params: IncidentQuery) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'incidents', params],
    queryFn: ({ signal }) => api.get<IncidentPage>(`${base(ws)}/incidents${qs(params)}`, signal),
    placeholderData: keepPreviousData,
  })
}

export function useIncident(id: string | undefined) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'incident', id],
    queryFn: ({ signal }) => api.get<IncidentDetail>(`${base(ws)}/incidents/${id}`, signal),
    enabled: !!id,
  })
}

export function useIncidentSummary(id: string | undefined) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'incident', id, 'summary'],
    queryFn: ({ signal }) => api.get<IncidentSummary>(`${base(ws)}/incidents/${id}/summary`, signal),
    enabled: !!id,
  })
}

export function useNotifications(params: { status?: string; incident?: string; limit?: number }) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'notifications', params],
    queryFn: ({ signal }) => api.get<{ items: Notification[] }>(`${base(ws)}/notifications${qs(params)}`, signal),
  })
}

export function useEvents(limit = 30) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'events', limit],
    queryFn: ({ signal }) => api.get<{ items: WorkspaceEvent[] }>(`${base(ws)}/events${qs({ limit })}`, signal),
  })
}

export function useStatusPages() {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'status-pages'],
    queryFn: ({ signal }) => api.get<{ items: StatusPage[] }>(`${base(ws)}/status-pages`, signal),
  })
}

export function useStatusPage(id: string | undefined) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'status-page', id],
    queryFn: ({ signal }) => api.get<StatusPageDetail>(`${base(ws)}/status-pages/${id}`, signal),
    enabled: !!id,
  })
}

export function useStatusPreview(id: string | undefined) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'status-page', id, 'preview'],
    queryFn: ({ signal }) => api.get<PublicPage>(`${base(ws)}/status-pages/${id}/preview`, signal),
    enabled: !!id,
  })
}

export function useAlerting() {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'alerts'],
    queryFn: ({ signal }) => api.get<Alerting>(`${base(ws)}/alert-rules`, signal),
  })
}

export function useMembers() {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'members'],
    queryFn: ({ signal }) => api.get<{ items: Member[] }>(`${base(ws)}/members`, signal),
  })
}

export function useAuditLog(enabled: boolean) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'audit'],
    queryFn: ({ signal }) => api.get<{ items: AuditEntry[] }>(`${base(ws)}/audit-log${qs({ limit: 100 })}`, signal),
    enabled,
  })
}

export function useSystem(enabled: boolean) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'system'],
    queryFn: ({ signal }) => api.get<SystemStatus>(`${base(ws)}/system`, signal),
    enabled,
    refetchInterval: 10_000,
  })
}

export function useDemoTarget(enabled: boolean) {
  const { ws } = useWorkspace()
  return useQuery({
    queryKey: ['w', ws, 'demo'],
    queryFn: ({ signal }) => api.get<DemoTarget>(`${base(ws)}/demo/target`, signal),
    enabled,
    retry: false,
  })
}

export function usePublicStatus(slug: string) {
  return useQuery({
    queryKey: ['public', slug],
    queryFn: ({ signal }) => api.get<PublicPage>(`/api/public/status/${encodeURIComponent(slug)}`, signal),
    refetchInterval: 30_000,
    retry: 1,
  })
}

/** useWsMutation wraps a workspace-scoped write and invalidates the workspace cache. */
export function useWsMutation<TVars, TData = unknown>(fn: (ws: string, vars: TVars) => Promise<TData>) {
  const { ws } = useWorkspace()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (vars: TVars) => fn(ws, vars),
    onSettled: () => qc.invalidateQueries({ queryKey: ['w', ws] }),
  })
}

export const mutations = {
  createMonitor: (ws: string, body: MonitorInput) => api.post<MonitorDetail>(`${base(ws)}/monitors`, body),
  updateMonitor: (ws: string, v: { id: string; body: MonitorInput }) =>
    api.patch<MonitorDetail>(`${base(ws)}/monitors/${v.id}`, v.body),
  deleteMonitor: (ws: string, id: string) => api.del(`${base(ws)}/monitors/${id}`),
  bulkMonitors: (ws: string, v: { ids: string[]; action: 'pause' | 'resume' }) =>
    api.post<{ updated: number }>(`${base(ws)}/monitors/bulk`, v),
  runNow: (ws: string, id: string) => api.post<Run>(`${base(ws)}/monitors/${id}/run`),
  validateTarget: (ws: string, url: string) =>
    api.post<{ ok: boolean; message?: string; note?: string }>(`${base(ws)}/monitors/validate-target`, { url }),
  acknowledge: (ws: string, id: string) => api.post<IncidentActionResult>(`${base(ws)}/incidents/${id}/acknowledge`),
  assign: (ws: string, v: { id: string; user_id: string | null }) =>
    api.post<IncidentActionResult>(`${base(ws)}/incidents/${v.id}/assign`, { user_id: v.user_id }),
  note: (ws: string, v: { id: string; body: string }) =>
    api.post<IncidentActionResult>(`${base(ws)}/incidents/${v.id}/notes`, { body: v.body }),
  severity: (ws: string, v: { id: string; severity: string }) =>
    api.post<IncidentActionResult>(`${base(ws)}/incidents/${v.id}/severity`, { severity: v.severity }),
  resolve: (ws: string, v: { id: string; note?: string }) =>
    api.post<IncidentActionResult>(`${base(ws)}/incidents/${v.id}/resolve`, v.note ? { note: v.note } : {}),
  updateDraft: (ws: string, v: { id: string; body: unknown }) =>
    api.patch<StatusPageDetail>(`${base(ws)}/status-pages/${v.id}`, v.body),
  publishPage: (ws: string, id: string) =>
    api.post<StatusPageDetail>(`${base(ws)}/status-pages/${id}/publish`, { confirm: true }),
  createStatusIncident: (ws: string, v: { pageId: string; body: unknown }) =>
    api.post<{ id: string }>(`${base(ws)}/status-pages/${v.pageId}/incidents`, v.body),
  addStatusUpdate: (ws: string, v: { sid: string; status: string; body: string }) =>
    api.post<{ id: string }>(`${base(ws)}/status-incidents/${v.sid}/updates`, { status: v.status, body: v.body }),
  publishStatusUpdate: (ws: string, uid: string) =>
    api.post(`${base(ws)}/status-updates/${uid}/publish`, { confirm: true }),
  deleteStatusUpdate: (ws: string, uid: string) => api.del(`${base(ws)}/status-updates/${uid}`),
  createRule: (ws: string, body: unknown) => api.post(`${base(ws)}/alert-rules`, body),
  updateRule: (ws: string, v: { id: string; body: unknown }) => api.patch(`${base(ws)}/alert-rules/${v.id}`, v.body),
  deleteRule: (ws: string, id: string) => api.del(`${base(ws)}/alert-rules/${id}`),
  createChannel: (ws: string, body: unknown) => api.post(`${base(ws)}/channels`, body),
  updateChannel: (ws: string, v: { id: string; body: unknown }) => api.patch(`${base(ws)}/channels/${v.id}`, v.body),
  deleteChannel: (ws: string, id: string) => api.del(`${base(ws)}/channels/${id}`),
  testChannel: (ws: string, id: string) => api.post<{ notification_id: string }>(`${base(ws)}/channels/${id}/test`),
  updateSettings: (ws: string, body: { name?: string; display_timezone?: string }) =>
    api.patch<WorkspaceInfo>(`${base(ws)}/settings`, body),
  setRole: (ws: string, v: { userId: string; role: string }) =>
    api.patch(`${base(ws)}/members/${v.userId}`, { role: v.role }),
  setTargetMode: (ws: string, v: { service: string; mode: string }) =>
    api.post<DemoTarget>(`${base(ws)}/demo/target`, v),
  duplicateJobs: (ws: string) => api.post<{ runs: number; messages_sent: number }>(`${base(ws)}/demo/duplicate-jobs`),
}
