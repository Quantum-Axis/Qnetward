package api

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"qnetward/internal/platform/mailer"
	"qnetward/internal/platform/notify"
	"qnetward/internal/store"
)

const maxSnoozeMinutes = 7 * 24 * 60

// handleOpenAlerts lists what is wrong now (GET), and lets someone say they
// are on an alert or silence it for a while (POST).
func (srv *Server) handleOpenAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiError{Error: "method not allowed"})
		return
	}
	user, ok := srv.requireActor(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	alerts, err := srv.store.OpenAlerts(ctx, user.WorkspaceID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
		return
	}

	if !srv.isAllowedRequestOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiError{Error: "forbidden origin"})
		return
	}
	var req struct {
		Key     string `json:"key"`
		Action  string `json:"action"`
		Minutes int    `json:"minutes"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	i := slices.IndexFunc(alerts, func(a store.OpenAlert) bool { return a.Key == req.Key })
	if i < 0 || (alerts[i].Resolved && req.Action != "wake") {
		writeJSON(w, http.StatusNotFound, apiError{Error: store.ErrAlertNotOpen.Error()})
		return
	}
	alert := alerts[i]
	details := map[string]any{}
	switch req.Action {
	case "ack", "unack":
		err = srv.store.AckAlert(ctx, user.WorkspaceID, user.ID, alert, req.Action == "ack")
	case "snooze":
		if req.Minutes < 5 || req.Minutes > maxSnoozeMinutes {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "minutes must be between 5 and 10080 (7 days)"})
			return
		}
		details["minutes"] = req.Minutes
		err = srv.store.SnoozeAlert(ctx, user.WorkspaceID, user.ID, alert, time.Now().Add(time.Duration(req.Minutes)*time.Minute))
	case "wake":
		err = srv.store.SnoozeAlert(ctx, user.WorkspaceID, user.ID, alert, time.Time{})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: "action must be ack, unack, snooze, or wake"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	actions := map[string]string{"ack": "alert.acknowledged", "unack": "alert.released", "snooze": "alert.snoozed", "wake": "alert.woken"}
	srv.recordAudit(r, user.WorkspaceID, user.User, actions[req.Action], auditTarget{Type: "alert", ID: alert.Key, Label: alert.Title}, details)
	// The rest of the team hears who took it, where they heard about it.
	if req.Action == "ack" && alert.AckedAt == nil {
		name := strings.TrimSpace(user.Name)
		if name == "" {
			name = user.Email
		}
		srv.notifyChannels(user.WorkspaceID, alert.Group, notify.Message{Event: "alert.acknowledged", Severity: "info",
			Title: name + " is looking into it", Summary: alert.Title + ".", Target: alert.Title, URL: srv.buildConfiguredDashboardURL("open-alerts"), At: time.Now().UTC()})
	}
	alerts, err = srv.store.OpenAlerts(ctx, user.WorkspaceID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

// snoozed reports whether someone silenced alerts about a subject. If that
// can't be read the alert goes out: too many beats a missed one.
func (srv *Server) snoozed(workspaceID int64, key string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	on, err := srv.store.AlertSnoozed(ctx, workspaceID, key)
	if err != nil {
		log.Printf("checking the snooze on %s in workspace %d failed: %v", key, workspaceID, err)
	}
	return on
}

// watchSnoozes says how things stand when a snooze runs out, since everything
// about its subject was silent meanwhile.
func (srv *Server) watchSnoozes(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ended, err := srv.store.ClaimEndedSnoozes(ctx)
	if err != nil {
		log.Printf("checking for ended snoozes failed: %v", err)
		return
	}
	open := map[int64][]store.OpenAlert{}
	for _, e := range ended {
		alerts, ok := open[e.WorkspaceID]
		if !ok {
			if alerts, err = srv.store.AllOpenAlerts(ctx, e.WorkspaceID, true); err != nil {
				log.Printf("listing open alerts for workspace %d failed: %v", e.WorkspaceID, err)
				continue
			}
			open[e.WorkspaceID] = alerts
		}
		in := mailer.AlertEmailInput{Severity: "success", Title: "Resolved: " + e.Title, Summary: "This cleared up while its alerts were snoozed.", Target: e.Title,
			TriggeredAt: time.Now().UTC(), DashboardURL: srv.buildConfiguredDashboardURL("open-alerts")}
		event, group := "alert.resolved", alertGroup(e.Key)
		if i := slices.IndexFunc(alerts, func(a store.OpenAlert) bool { return a.Key == e.Key && !a.Resolved }); i >= 0 {
			a := alerts[i]
			in.Severity, in.Title, in.To = "warning", "Still open: "+a.Title, a.Email
			in.Summary = strings.TrimSpace(fmt.Sprintf("The snooze is over and this has been open since %s. %s", a.Since.UTC().Format("15:04 UTC on 2 Jan"), a.Detail))
			event = "alert.reminder"
		}
		srv.notifyChannels(e.WorkspaceID, group, toNotice(in, event))
		srv.emailAlert(in)
		srv.events.publish(e.WorkspaceID, liveEvent{Type: EventAlert})
	}
}

// alertGroup is the channel event an alert's subject belongs to.
func alertGroup(key string) string {
	kind, _, _ := strings.Cut(key, ":")
	switch kind {
	case "rule":
		return store.ChannelEventAlertRules
	case "host":
		return store.ChannelEventHosts
	case "device", "interface":
		return store.ChannelEventDevices
	case "agent":
		return store.ChannelEventAgents
	}
	return store.ChannelEventMonitors
}
