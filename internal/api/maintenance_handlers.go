package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"qnetward/internal/store"
)

type maintenanceRequest struct {
	ID         int64     `json:"id"`
	Title      string    `json:"title"`
	StartsAt   time.Time `json:"starts_at"`
	EndsAt     time.Time `json:"ends_at"`
	Repeats    string    `json:"repeats"`
	Everything bool      `json:"everything"`
	MonitorIDs []int64   `json:"monitor_ids"`
	Public     *bool     `json:"public"`
}

// handleMaintenance lists, saves, and deletes planned maintenance windows.
func (srv *Server) handleMaintenance(w http.ResponseWriter, r *http.Request) {
	user, ok := srv.requireActor(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && !srv.isAllowedRequestOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiError{Error: "forbidden origin"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		windows, err := srv.store.ListMaintenance(ctx, user.WorkspaceID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"windows": windows})
	case http.MethodPost:
		var req maintenanceRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
			return
		}
		saved, err := srv.store.SaveMaintenance(ctx, store.MaintenanceWindow{ID: req.ID, WorkspaceID: user.WorkspaceID, UserID: user.ID, Title: req.Title,
			StartsAt: req.StartsAt, EndsAt: req.EndsAt, Repeats: req.Repeats, Everything: req.Everything, MonitorIDs: req.MonitorIDs,
			Public: req.Public == nil || *req.Public})
		if err != nil {
			switch {
			case errors.Is(err, store.ErrMaintenanceNotFound):
				writeJSON(w, http.StatusNotFound, apiError{Error: err.Error()})
			case errors.Is(err, store.ErrMaintenanceLimit):
				writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
			default:
				writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
			}
			return
		}
		status, action := http.StatusOK, "maintenance.updated"
		if req.ID == 0 {
			status, action = http.StatusCreated, "maintenance.created"
		}
		srv.recordAudit(r, user.WorkspaceID, user.User, action, idTarget("maintenance", saved.ID, saved.Title),
			map[string]any{"starts_at": saved.StartsAt, "ends_at": saved.EndsAt, "repeats": saved.Repeats, "everything": saved.Everything, "monitors": len(saved.MonitorIDs)})
		writeJSON(w, status, saved)
	case http.MethodDelete:
		id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "id must be a maintenance window id"})
			return
		}
		title, err := srv.store.DeleteMaintenance(ctx, user.WorkspaceID, id)
		if err != nil {
			if errors.Is(err, store.ErrMaintenanceNotFound) {
				writeJSON(w, http.StatusNotFound, apiError{Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
			return
		}
		srv.recordAudit(r, user.WorkspaceID, user.User, "maintenance.deleted", idTarget("maintenance", id, title), nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiError{Error: "method not allowed"})
	}
}
