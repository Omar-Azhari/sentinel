package api

import (
	"net/http"
)

type demoAccount struct {
	Email     string `json:"email"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Workspace string `json:"workspace"`
}

type publicConfig struct {
	Environment  string        `json:"environment"`
	DemoMode     bool          `json:"demo_mode"`
	DemoAccounts []demoAccount `json:"demo_accounts"`
}

// handlePublicConfig tells the sign-in page whether this is a demo
// deployment. Demo accounts are listed only in demo mode, which production
// configuration refuses (see config.Load). Passwords are never returned.
func (s *Server) handlePublicConfig(w http.ResponseWriter, r *http.Request, _ *reqCtx) error {
	out := publicConfig{Environment: s.Cfg.Env, DemoMode: s.Cfg.DemoMode && !s.Cfg.IsProduction(), DemoAccounts: []demoAccount{}}
	if out.DemoMode {
		rows, err := s.Pool.Query(r.Context(), `SELECT u.email, u.name, m.role, w.name FROM memberships m
			JOIN users u ON u.id = m.user_id JOIN workspaces w ON w.id = m.workspace_id
			ORDER BY w.created_at, CASE m.role WHEN 'owner' THEN 1 WHEN 'engineer' THEN 2 ELSE 3 END, u.email LIMIT 12`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a demoAccount
			if err := rows.Scan(&a.Email, &a.Name, &a.Role, &a.Workspace); err != nil {
				return err
			}
			out.DemoAccounts = append(out.DemoAccounts, a)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}
