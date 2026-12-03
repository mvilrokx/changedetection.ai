package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// retryDelays are the waits before each retry. A notification whose last retry fails is marked failed.
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

const (
	errNoTargets = "no notification URL is configured"
	testTitle    = "Website monitor test"
	testMessage  = "Test from your website monitor. Notifications will arrive here."

	// budgetUsedUpPercent is the budget threshold at which the gate refuses AI calls.
	budgetUsedUpPercent = 100
)

type Clock interface {
	Now() time.Time
}

// Notifier delivers the notifications in the store. All its state is in the store, so a restarted app carries on
// where it stopped.
type Notifier struct {
	store  *store.Store
	bus    *events.Bus
	sender Sender
	gate   *spend.Gate
	ledger *spend.Ledger
	clock  Clock
	// appURL is where the UI answers, such as http://192.168.1.50:9999. A monitor's notification links to it.
	appURL string

	// deliverMu stops a slow DeliverDue and the next one from both sending the same notification.
	deliverMu sync.Mutex
}

func New(
	st *store.Store,
	bus *events.Bus,
	sender Sender,
	gate *spend.Gate,
	ledger *spend.Ledger,
	clock Clock,
	appURL string,
) *Notifier {
	return &Notifier{store: st, bus: bus, sender: sender, gate: gate, ledger: ledger, clock: clock, appURL: appURL}
}

// DeliverDue sends every pending notification that is due and records the outcome on it. A failed delivery is
// recorded, not returned: the error is for a store that doesn't work.
func (n *Notifier) DeliverDue(ctx context.Context) error {
	n.deliverMu.Lock()
	defer n.deliverMu.Unlock()

	now := n.clock.Now()
	q := n.store.Q()
	due, err := q.ListDueNotifications(ctx, ts(now))
	if err != nil {
		return fmt.Errorf("notify: list the due notifications: %w", err)
	}
	if len(due) == 0 {
		return nil
	}
	settings, err := q.GetSettings(ctx)
	if err != nil {
		return fmt.Errorf("notify: read the default notification URLs: %w", err)
	}
	for _, row := range due {
		targets, msg, err := n.prepare(ctx, row, settings.DefaultNotifyUrls)
		if err != nil {
			return err
		}
		if err := q.UpdateNotificationDelivery(ctx, n.deliver(row, targets, msg, now)); err != nil {
			return fmt.Errorf("notify: record the delivery of notification %d: %w", row.ID, err)
		}
		n.bus.Publish(events.Event{Kind: events.KindNotificationChanged, MonitorID: row.MonitorID.Int64, At: now})
	}
	return nil
}

// prepare returns where row goes and what it says. The targets are the monitor's override URLs when it has them, and
// the defaults otherwise. A monitor's notification links to its page and to the monitor in the app. A budget
// notification belongs to no monitor, so it goes to the defaults and links to nothing.
func (n *Notifier) prepare(ctx context.Context, row db.Notification, defaults string) ([]string, Message, error) {
	msg := Message{Title: row.Title, Body: row.Message}
	if !row.MonitorID.Valid {
		return SplitURLs(defaults), msg, nil
	}
	m, err := n.store.Q().GetMonitor(ctx, row.MonitorID.Int64)
	if err != nil {
		return nil, Message{}, fmt.Errorf("notify: read monitor %d for notification %d: %w",
			row.MonitorID.Int64, row.ID, err)
	}
	msg.Page = m.StartUrl
	if n.appURL != "" {
		msg.App = n.appURL + "/monitors/" + strconv.FormatInt(m.ID, 10)
	}
	if m.NotifyOverrideUrls.Valid {
		return SplitURLs(m.NotifyOverrideUrls.String), msg, nil
	}
	return SplitURLs(defaults), msg, nil
}

// deliver sends row to every target and returns the row's new delivery state. A failure on any target retries the
// whole notification, since the store keeps one state per notification.
func (n *Notifier) deliver(
	row db.Notification,
	targets []string,
	msg Message,
	now time.Time,
) db.UpdateNotificationDeliveryParams {
	next := db.UpdateNotificationDeliveryParams{ID: row.ID, Attempts: row.Attempts}
	if len(targets) == 0 {
		next.Status = "failed"
		next.LastError = nullString(errNoTargets)
		return next
	}

	var errs []error
	for _, url := range targets {
		if err := n.sender.Send(url, msg); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", url, err))
		}
	}
	next.Attempts++
	if len(errs) == 0 {
		next.Status = "sent"
		return next
	}
	next.LastError = nullString(Redact(errors.Join(errs...).Error(), targets))
	if next.Attempts > int64(len(retryDelays)) {
		next.Status = "failed"
		return next
	}
	next.Status = "pending"
	next.NextAttemptAt = nullString(ts(now.Add(retryDelays[next.Attempts-1])))
	return next
}

// SendTest sends one test message to url, with no row and no retry, and returns the redacted error.
func (n *Notifier) SendTest(_ context.Context, url string) error {
	if err := n.sender.Send(url, Message{Title: testTitle, Body: testMessage}); err != nil {
		return errors.New(Redact(err.Error(), []string{url}))
	}
	return nil
}

// CheckBudget stores a budget notification for each threshold the month's spend has newly crossed. The gate reports
// each threshold once a month.
func (n *Notifier) CheckBudget(ctx context.Context) error {
	now := n.clock.Now()
	crossed, err := n.gate.Crossed(ctx, now)
	if err != nil {
		return fmt.Errorf("notify: check the budget thresholds: %w", err)
	}
	if len(crossed) == 0 {
		return nil
	}
	spent, err := n.ledger.MonthSpend(ctx, now)
	if err != nil {
		return fmt.Errorf("notify: read this month's spend: %w", err)
	}
	settings, err := n.store.Q().GetSettings(ctx)
	if err != nil {
		return fmt.Errorf("notify: read the budget: %w", err)
	}
	for _, threshold := range crossed {
		message := fmt.Sprintf("$%.2f of $%.2f of this month's AI budget is spent.", spent, settings.MonthlyBudgetUsd)
		if threshold >= budgetUsedUpPercent {
			message += " AI features are paused until next month or a higher budget. Routine checks carry on."
		}
		if _, err := n.store.Q().InsertNotification(ctx, db.InsertNotificationParams{
			Kind:          "budget",
			Title:         fmt.Sprintf("AI budget %d%% used", threshold),
			Message:       message,
			Status:        "pending",
			NextAttemptAt: nullString(ts(now)),
			CreatedAt:     ts(now),
		}); err != nil {
			return fmt.Errorf("notify: store the %d%% budget notification: %w", threshold, err)
		}
		n.bus.Publish(events.Event{Kind: events.KindNotificationChanged, At: now})
	}
	return nil
}

// SplitURLs returns the URLs in a one-URL-per-line setting, skipping blank lines.
func SplitURLs(text string) []string {
	var urls []string
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			urls = append(urls, line)
		}
	}
	return urls
}

// ts is the store's one time format.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
