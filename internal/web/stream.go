package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/web/components"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

// timesEvery is how often a stream re-renders relative times such as "checked 40s ago".
const timesEvery = 15 * time.Second

// dashboardKinds are the events that change what the dashboard shows. Exploration steps show only on the monitor's
// own page.
var dashboardKinds = map[events.Kind]bool{
	events.KindCheckStarted:        true,
	events.KindCheckFinished:       true,
	events.KindStatusChanged:       true,
	events.KindExplorationStep:     false,
	events.KindNotificationChanged: true,
	events.KindSpendChanged:        true,
}

// dashboardStream keeps one open dashboard current. It sends the full state first. Then, for each event, it
// re-renders only the affected row and the summary, and every 15 s the relative times. It ends when the client
// leaves or the server shuts down.
func (s *Server) dashboardStream(w http.ResponseWriter, r *http.Request) {
	// The stream stays open for as long as the page does, past the server's write timeout. (net/http lifts the read
	// deadline itself once the request is read.)
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		s.log.ErrorContext(r.Context(), "web: open the dashboard stream", "err", err)
		http.Error(w, "The stream couldn't be opened. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	// Subscribing before reading the state means no change falls between the two.
	changes, unsubscribe := s.bus.Subscribe()
	defer unsubscribe()
	ticks, stop := s.clock.NewTicker(timesEvery)
	defer stop()

	ctx := r.Context()
	sse := datastar.NewSSE(w, r)
	known, err := s.sendDashboard(ctx, sse)
	for err == nil {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-changes:
			if !ok {
				return
			}
			if dashboardKinds[e.Kind] {
				err = s.sendChange(ctx, sse, e.MonitorID, known)
			}
		case <-ticks:
			err = s.sendTimes(ctx, sse)
		}
	}
	// A client that left mid-send isn't a failure.
	if ctx.Err() == nil {
		s.log.ErrorContext(ctx, "web: the dashboard stream failed", "err", err)
	}
}

// sendDashboard sends the summary, every row and the banners, and returns the IDs of the rows it sent.
func (s *Server) sendDashboard(ctx context.Context, sse *datastar.ServerSentEventGenerator) (map[int64]bool, error) {
	d, err := s.loadDashboard(ctx)
	if err != nil {
		return nil, err
	}
	banners, err := s.banners(ctx)
	if err != nil {
		return nil, err
	}
	known := map[int64]bool{}
	for _, r := range d.Rows {
		known[r.ID] = true
	}
	return known, patch(ctx, sse, components.SummaryBar(d.Summary), components.MonitorRows(d.Rows),
		components.Banners(banners))
}

// sendChange re-renders the summary and monitorID's row. A monitor that is new to this stream, or gone, changes the
// list itself, so the whole list is sent and known updated. Someone else's monitor changes only the shared spend.
func (s *Server) sendChange(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	monitorID int64,
	known map[int64]bool,
) error {
	set, err := s.loadMonitors(ctx)
	if err != nil {
		return err
	}
	summary, err := s.summary(ctx, set)
	if err != nil {
		return err
	}
	if monitorID == 0 {
		return patch(ctx, sse, components.SummaryBar(summary))
	}
	m, exists := set.find(monitorID)
	if !exists && !known[monitorID] {
		return patch(ctx, sse, components.SummaryBar(summary))
	}
	if !exists || !known[monitorID] {
		return s.sendRows(ctx, sse, set, summary, known)
	}
	row, err := s.row(ctx, m, set.notifyFailed[m.ID])
	if err != nil {
		return err
	}
	return patch(ctx, sse, components.MonitorRow(row), components.SummaryBar(summary))
}

// sendRows re-renders the whole list and the summary, and sets known to the IDs of the rows it sent.
func (s *Server) sendRows(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	set monitorSet,
	summary components.Summary,
	known map[int64]bool,
) error {
	rows, err := s.rows(ctx, set)
	if err != nil {
		return err
	}
	clear(known)
	for _, r := range rows {
		known[r.ID] = true
	}
	return patch(ctx, sse, components.MonitorRows(rows), components.SummaryBar(summary))
}

// sendTimes re-renders what depends on the clock or on the app's health: each row's "checked" time, the summary and
// the banners.
func (s *Server) sendTimes(ctx context.Context, sse *datastar.ServerSentEventGenerator) error {
	d, err := s.loadDashboard(ctx)
	if err != nil {
		return err
	}
	banners, err := s.banners(ctx)
	if err != nil {
		return err
	}
	parts := []templ.Component{components.SummaryBar(d.Summary), components.Banners(banners)}
	for _, r := range d.Rows {
		parts = append(parts, components.Checked(r))
	}
	return patch(ctx, sse, parts...)
}

// patch sends parts in one event. Each has an id, so Datastar morphs each into the element with the same id.
func patch(ctx context.Context, sse *datastar.ServerSentEventGenerator, parts ...templ.Component) error {
	var b strings.Builder
	for _, p := range parts {
		if err := p.Render(ctx, &b); err != nil {
			return fmt.Errorf("render: %w", err)
		}
	}
	if err := sse.PatchElements(b.String()); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}
