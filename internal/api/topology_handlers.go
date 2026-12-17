package api

import (
	"context"
	"net/http"
	"time"

	"qnetward/internal/store"
	"qnetward/internal/topology"
)

// handleTopology returns the map of how the workspace's network devices are
// connected, built from what they last reported.
func (srv *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apiError{Error: "method not allowed"})
		return
	}
	user, ok := srv.requireActorFor(w, r, store.ScopeRead)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	devices, err := srv.store.ListDevices(ctx, user.WorkspaceID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, topology.Build(devices))
}
