package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/rclsilver-org/home-genie/server/internal/store"
)

// manualFiring is an alert that asks to be closed by a person: the label
// close=manual, as an intrusion rule sets it.
func manualFiring(fingerprint string) alertmanagerAlert {
	incoming := firing(fingerprint, "warning")
	incoming.Labels["close"] = "manual"
	return incoming
}

// resolutionMessages counts the messages that announced the alert as over.
func resolutionMessages(t *testing.T, repository *store.Store, userID int64) int {
	t.Helper()
	events, err := repository.EventsSince(userID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event.Kind != "message.new" {
			continue
		}
		var message messagePayload
		if err := json.Unmarshal(event.Payload, &message); err != nil {
			t.Fatal(err)
		}
		if message.AlertResolved {
			count++
		}
	}
	return count
}

func TestCloseManualHoldsResolutionUntilAcknowledged(t *testing.T) {
	s, repository := newTestServer(t)
	user := withLocalAccount(t, repository, "thomas", testPassword)
	channel, publishToken := issueChannelAndToken(t, repository, "alerts")
	token := session(t, s, "thomas", testPassword)

	incoming := manualFiring("intrusion")
	webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	id := alertsOf(t, s, token, channel.ID, true)[0].ID
	next := time.Now().Add(time.Hour)
	if err := repository.SetNextReminder(id, &next, 1); err != nil {
		t.Fatal(err)
	}

	// The source recovers at 3 a.m.: nobody has seen the alert yet.
	endsAt := time.Date(2026, 9, 10, 20, 15, 0, 0, time.UTC)
	incoming.Status = store.AlertResolved
	incoming.EndsAt = endsAt.Format(time.RFC3339)
	r := webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	if counts := decode[map[string]int](t, r); counts["held"] != 1 || counts["resolved"] != 0 {
		t.Fatalf("resolution of a close=manual alert: %+v", counts)
	}

	// Still open, still reminding, and the phone was told nothing: its
	// notification is not replaced by a resolution.
	open := alertsOf(t, s, token, channel.ID, true)
	if len(open) != 1 || open[0].ID != id || open[0].SourceResolvedAt == nil ||
		!open[0].SourceResolvedAt.Equal(endsAt) {
		t.Fatalf("held alert = %+v", open)
	}
	stored, err := repository.AlertByID(id)
	if err != nil || stored.NextReminderAt == nil || stored.Status != store.AlertFiring {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if n := resolutionMessages(t, repository, user.ID); n != 0 {
		t.Fatalf("resolution messages while held = %d", n)
	}
	detail := decode[alertDetailPayload](t, call(t, s, http.MethodGet, fmt.Sprintf("/api/v1/alerts/%d", id), token, nil))
	held := false
	for _, entry := range detail.Log {
		if entry.Kind == "source_resolved" && entry.At.Equal(endsAt) {
			held = true
		}
	}
	if !held {
		t.Fatalf("log = %+v", detail.Log)
	}

	// Acknowledging it is what closes it, dated when the source recovered.
	call(t, s, http.MethodPost, fmt.Sprintf("/api/v1/alerts/%d/ack", id), token, nil)
	stored, err = repository.AlertByID(id)
	if err != nil || stored.Status != store.AlertResolved || stored.ResolvedAt == nil ||
		!stored.ResolvedAt.Equal(endsAt) || stored.AckedAt == nil || stored.NextReminderAt != nil {
		t.Fatalf("after ack = %+v, %v", stored, err)
	}
	if len(alertsOf(t, s, token, channel.ID, true)) != 0 {
		t.Fatal("acknowledged alert still open")
	}
	if n := resolutionMessages(t, repository, user.ID); n != 1 {
		t.Fatalf("resolution messages after ack = %d", n)
	}
}

func TestCloseManualResolvesAtOnceWhenAlreadyAcknowledged(t *testing.T) {
	s, repository := newTestServer(t)
	withLocalAccount(t, repository, "thomas", testPassword)
	channel, publishToken := issueChannelAndToken(t, repository, "alerts")
	token := session(t, s, "thomas", testPassword)

	incoming := manualFiring("seen")
	webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	id := alertsOf(t, s, token, channel.ID, true)[0].ID
	call(t, s, http.MethodPost, fmt.Sprintf("/api/v1/alerts/%d/ack", id), token, nil)

	// Somebody already saw it: there is nothing left to hold it open for.
	incoming.Status = store.AlertResolved
	r := webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	if counts := decode[map[string]int](t, r); counts["resolved"] != 1 || counts["held"] != 0 {
		t.Fatalf("counts = %+v", counts)
	}
	if len(alertsOf(t, s, token, channel.ID, true)) != 0 {
		t.Fatal("acknowledged close=manual alert not closed by its resolution")
	}
}

func TestCloseManualFiringAgainClearsTheHeldResolution(t *testing.T) {
	s, repository := newTestServer(t)
	withLocalAccount(t, repository, "thomas", testPassword)
	channel, publishToken := issueChannelAndToken(t, repository, "alerts")
	token := session(t, s, "thomas", testPassword)

	incoming := manualFiring("again")
	webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	id := alertsOf(t, s, token, channel.ID, true)[0].ID

	resolved := incoming
	resolved.Status = store.AlertResolved
	webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{resolved}})

	// The source fires again before anybody looked: the same occurrence goes
	// on, and the earlier recovery no longer holds.
	r := webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	if counts := decode[map[string]int](t, r); counts["refreshed"] != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	open := alertsOf(t, s, token, channel.ID, true)
	if len(open) != 1 || open[0].ID != id || open[0].SourceResolvedAt != nil {
		t.Fatalf("open = %+v", open)
	}

	// Acknowledged while the source still fires, it stays open until the
	// source recovers, as any other alert.
	call(t, s, http.MethodPost, fmt.Sprintf("/api/v1/alerts/%d/ack", id), token, nil)
	if open := alertsOf(t, s, token, channel.ID, true); len(open) != 1 {
		t.Fatalf("closed while still firing: %+v", open)
	}
}

func TestAlertWithoutCloseManualStillResolvesItself(t *testing.T) {
	s, repository := newTestServer(t)
	withLocalAccount(t, repository, "thomas", testPassword)
	channel, publishToken := issueChannelAndToken(t, repository, "alerts")
	token := session(t, s, "thomas", testPassword)

	incoming := firing("plain", "warning")
	incoming.Labels["close"] = "auto"
	webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	incoming.Status = store.AlertResolved
	r := webhook(t, s, "alerts", publishToken, alertmanagerWebhook{Alerts: []alertmanagerAlert{incoming}})
	if counts := decode[map[string]int](t, r); counts["resolved"] != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if len(alertsOf(t, s, token, channel.ID, true)) != 0 {
		t.Fatal("ordinary alert held open")
	}
}
