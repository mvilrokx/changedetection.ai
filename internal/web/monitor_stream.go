package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/web/components"

	"github.com/a-h/templ"
	"github.com/starfederation/datastar-go/datastar"
)

// monitorStream keeps one open monitor page current. It sends the whole body first. Then, for each event about this
// monitor, it re-renders only the affected pieces, and every 15 s the relative times. When the monitor's status
// changes, it sends the whole body, since each status has its own. When the monitor is gone, it sends the browser to
// the dashboard.
func (s *Server) monitorStream(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.Error(w, noSuchMonitor, http.StatusNotFound)
		return
	}
	// As for the dashboard's stream: it stays open past the server's write timeout.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		s.log.ErrorContext(r.Context(), "web: open a monitor's stream", "monitor", id, "err", err)
		http.Error(w, "The stream couldn't be opened. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	changes, unsubscribe := s.bus.Subscribe()
	defer unsubscribe()
	ticks, stop := s.clock.NewTicker(timesEvery)
	defer stop()

	ctx := r.Context()
	sse := datastar.NewSSE(w, r)
	status, err := s.sendMonitor(ctx, sse, id)
	for err == nil {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-changes:
			if !ok {
				return
			}
			if e.MonitorID == id {
				status, err = s.sendMonitorUpdate(
					ctx,
					sse,
					id,
					status,
					func(_ context.Context, v components.MonitorView) ([]templ.Component, error) {
						return changedParts(v, e.Kind), nil
					},
				)
			}
		case <-ticks:
			status, err = s.sendMonitorUpdate(ctx, sse, id, status, s.timeParts)
		}
	}
	if errors.Is(err, errMonitorGone) {
		err = sse.Redirect("/")
	}
	// A client that left mid-send isn't a failure.
	if err != nil && ctx.Err() == nil {
		s.log.ErrorContext(ctx, "web: a monitor's stream failed", "monitor", id, "err", err)
	}
}

// sendMonitor sends the page's body and the banners, and returns the status it rendered.
func (s *Server) sendMonitor(ctx context.Context, sse *datastar.ServerSentEventGenerator, id int64) (string, error) {
	v, err := s.loadMonitorView(ctx, id)
	if err != nil {
		return "", err
	}
	banners, err := s.banners(ctx)
	if err != nil {
		return "", err
	}
	return v.Header.Status, patch(ctx, sse, components.MonitorBody(v), components.Banners(banners))
}

// sendMonitorUpdate re-reads the monitor and sends the pieces that pick chooses. It sends the whole body instead when
// the status is no longer the one the stream last rendered. It returns the status it rendered.
func (s *Server) sendMonitorUpdate(ctx context.Context, sse *datastar.ServerSentEventGenerator, id int64, status string,
	pick func(context.Context, components.MonitorView) ([]templ.Component, error),
) (string, error) {
	v, err := s.loadMonitorView(ctx, id)
	if err != nil {
		return status, err
	}
	if v.Header.Status != status {
		return v.Header.Status, patch(ctx, sse, components.MonitorBody(v))
	}
	parts, err := pick(ctx, v)
	if err != nil {
		return status, err
	}
	if len(parts) == 0 {
		return status, nil
	}
	return status, patch(ctx, sse, parts...)
}

// changedParts are the pieces of v that an event of kind can change. The forms are never among them, so an event
// can't reset what the person is typing.
func changedParts(v components.MonitorView, kind events.Kind) []templ.Component {
	switch {
	case v.Exploring != nil && kind == events.KindExplorationStep:
		return []templ.Component{components.FeedList(v.Exploring.Feed)}
	case v.Exploring != nil && kind == events.KindSpendChanged:
		return []templ.Component{components.ExplorationCost(v.Exploring.Cost)}
	case v.Exploring != nil:
		return []templ.Component{
			components.Header(v.Header), components.FeedList(v.Exploring.Feed),
			components.ExplorationCost(v.Exploring.Cost),
		}
	case v.Monitoring != nil && kind == events.KindExplorationStep:
		// A re-explore's steps show only in the timeline's entry once it ends.
		return nil
	case v.Monitoring != nil && kind == events.KindSpendChanged:
		return []templ.Component{components.MonitorCost(v.Monitoring.Facts.Cost)}
	case v.Monitoring != nil:
		return []templ.Component{
			components.Header(v.Header), components.ConditionText(v.Monitoring.Condition),
			components.FactsList(v.Monitoring.Facts), components.LastCheckDetails(v.Monitoring.LastCheck),
			components.Timeline(v.Monitoring.Timeline),
		}
	}
	return []templ.Component{components.Header(v.Header)}
}

// timeParts are what depends on the clock or the app's health: the relative times, the next check and the banners.
func (s *Server) timeParts(ctx context.Context, v components.MonitorView) ([]templ.Component, error) {
	banners, err := s.banners(ctx)
	if err != nil {
		return nil, err
	}
	parts := []templ.Component{components.Banners(banners), components.Header(v.Header)}
	if v.Monitoring != nil {
		parts = append(
			parts,
			components.FactsList(v.Monitoring.Facts),
			components.Timeline(v.Monitoring.Timeline),
			components.LastCheckDetails(v.Monitoring.LastCheck),
		)
	}
	return parts, nil
}
