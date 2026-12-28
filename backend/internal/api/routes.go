package api

import (
	"context"
	"net/http"
	"time"

	"sentinel/internal/model"
)

func (s *Server) routes() {
	viewer, engineer, owner := model.RoleViewer, model.RoleEngineer, model.RoleOwner

	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /readyz", s.handleReady)

	s.public("POST /api/auth/login", s.handleLogin)
	s.authed("POST /api/auth/logout", s.handleLogout)
	s.authed("GET /api/auth/session", s.handleSession)

	s.public("GET /api/public/status/{slug}", s.handlePublicStatus)
	s.public("GET /api/public/config", s.handlePublicConfig)

	const w = "/api/w/{ws}"
	s.ws("GET "+w, viewer, s.handleWorkspace)
	s.ws("PATCH "+w+"/settings", owner, s.handleUpdateSettings)
	s.ws("GET "+w+"/members", viewer, s.handleMembers)
	s.ws("PATCH "+w+"/members/{uid}", owner, s.handleSetRole)
	s.ws("GET "+w+"/audit-log", owner, s.handleAuditLog)
	s.ws("GET "+w+"/system", engineer, s.handleSystem)

	s.ws("GET "+w+"/overview", viewer, s.handleOverview)
	s.ws("GET "+w+"/events", viewer, s.handleEvents)
	s.ws("GET "+w+"/stream", viewer, s.handleStream)
	s.ws("GET "+w+"/services", viewer, s.handleServices)

	s.ws("GET "+w+"/monitors", viewer, s.handleListMonitors)
	s.ws("POST "+w+"/monitors", engineer, s.handleCreateMonitor)
	s.ws("POST "+w+"/monitors/bulk", engineer, s.handleBulkMonitors)
	s.ws("POST "+w+"/monitors/validate-target", engineer, s.handleValidateTarget)
	s.ws("GET "+w+"/monitors/{id}", viewer, s.handleGetMonitor)
	s.ws("PATCH "+w+"/monitors/{id}", engineer, s.handleUpdateMonitor)
	s.ws("DELETE "+w+"/monitors/{id}", owner, s.handleDeleteMonitor)
	s.ws("POST "+w+"/monitors/{id}/run", engineer, s.handleRunNow)
	s.ws("GET "+w+"/monitors/{id}/checks", viewer, s.handleListChecks)
	s.ws("GET "+w+"/monitors/{id}/stats", viewer, s.handleMonitorStats)
	s.ws("GET "+w+"/runs/{run}", viewer, s.handleGetRun)

	s.ws("GET "+w+"/incidents", viewer, s.handleListIncidents)
	s.ws("GET "+w+"/incidents/{id}", viewer, s.handleGetIncident)
	s.ws("GET "+w+"/incidents/{id}/summary", viewer, s.handleIncidentSummary)
	s.ws("POST "+w+"/incidents/{id}/acknowledge", engineer, s.handleAcknowledge)
	s.ws("POST "+w+"/incidents/{id}/assign", engineer, s.handleAssign)
	s.ws("POST "+w+"/incidents/{id}/notes", engineer, s.handleNote)
	s.ws("POST "+w+"/incidents/{id}/severity", engineer, s.handleSeverity)
	s.ws("POST "+w+"/incidents/{id}/resolve", engineer, s.handleResolve)
	s.ws("GET "+w+"/notifications", viewer, s.handleNotifications)

	s.ws("GET "+w+"/status-pages", viewer, s.handleListStatusPages)
	s.ws("GET "+w+"/status-pages/{id}", viewer, s.handleGetStatusPage)
	s.ws("PATCH "+w+"/status-pages/{id}", engineer, s.handleUpdateStatusDraft)
	s.ws("GET "+w+"/status-pages/{id}/preview", viewer, s.handlePreviewStatusPage)
	s.ws("POST "+w+"/status-pages/{id}/publish", owner, s.handlePublishStatusPage)
	s.ws("POST "+w+"/status-pages/{id}/incidents", engineer, s.handleCreateStatusIncident)
	s.ws("POST "+w+"/status-incidents/{sid}/updates", engineer, s.handleAddStatusUpdate)
	s.ws("POST "+w+"/status-updates/{uid}/publish", engineer, s.handlePublishStatusUpdate)
	s.ws("DELETE "+w+"/status-updates/{uid}", engineer, s.handleDeleteStatusUpdate)

	s.ws("GET "+w+"/alert-rules", viewer, s.handleListRules)
	s.ws("POST "+w+"/alert-rules", owner, s.handleCreateRule)
	s.ws("PATCH "+w+"/alert-rules/{id}", owner, s.handleUpdateRule)
	s.ws("DELETE "+w+"/alert-rules/{id}", owner, s.handleDeleteRule)
	s.ws("POST "+w+"/channels", owner, s.handleCreateChannel)
	s.ws("PATCH "+w+"/channels/{id}", owner, s.handleUpdateChannel)
	s.ws("DELETE "+w+"/channels/{id}", owner, s.handleDeleteChannel)
	s.ws("POST "+w+"/channels/{id}/test", owner, s.handleTestChannel)

	s.ws("GET "+w+"/demo/target", viewer, s.handleDemoTargetState)
	s.ws("POST "+w+"/demo/target", engineer, s.handleDemoSetMode)
	s.ws("POST "+w+"/demo/duplicate-jobs", engineer, s.handleDemoDuplicates)

	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, errorBody("not_found", "No such endpoint.", requestID(r), nil))
	})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	checks := map[string]string{"postgres": "ok", "redis": "ok"}
	code := http.StatusOK
	if err := s.Pool.Ping(ctx); err != nil {
		checks["postgres"], code = "unavailable", http.StatusServiceUnavailable
	}
	if err := s.RDB.Ping(ctx).Err(); err != nil {
		checks["redis"], code = "unavailable", http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]any{"status": map[bool]string{true: "ready", false: "not_ready"}[code == http.StatusOK], "checks": checks})
}
