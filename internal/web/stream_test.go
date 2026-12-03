package web

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

type sseEvent struct {
	kind string
	data []string
}

// html is the event's elements, from its "elements" data lines.
func (ev sseEvent) html() string {
	var lines []string
	for _, d := range ev.data {
		if rest, ok := strings.CutPrefix(d, "elements "); ok {
			lines = append(lines, rest)
		}
	}
	return strings.Join(lines, "\n")
}

// line returns the value of the data line with the given key, such as "selector".
func (ev sseEvent) line(key string) string {
	for _, d := range ev.data {
		if rest, ok := strings.CutPrefix(d, key+" "); ok {
			return rest
		}
	}
	return ""
}

var rowID = regexp.MustCompile(`id="monitor-(\d+)"`)

// rows are the IDs of the monitor rows in the event.
func (ev sseEvent) rows() []int64 {
	var ids []int64
	for _, m := range rowID.FindAllStringSubmatch(ev.html(), -1) {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		ids = append(ids, id)
	}
	return ids
}

func (ev sseEvent) has(id string) bool { return strings.Contains(ev.html(), `id="`+id+`"`) }

type streamClient struct {
	events chan sseEvent
	// readErr gets how the stream ended.
	readErr chan error
	cancel  context.CancelFunc
}

func (c *streamClient) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case ev := <-c.events:
		return ev
	case err := <-c.readErr:
		t.Fatalf("the stream ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5 s")
	}
	panic("unreachable")
}

// startServer serves e's handler on a real TCP listener with timeouts t, until the test ends or the returned stop func
// is called. It returns the server's base URL and stop.
func (e *testEnv) startServer(tb testing.TB, t Timeouts) (string, func() error) {
	tb.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, l, e.handler, t) }()
	var stopped bool
	stop := func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		select {
		case err := <-served:
			return err
		case <-time.After(15 * time.Second):
			return errors.New("Serve didn't return within 15 s of its context ending")
		}
	}
	tb.Cleanup(func() {
		if err := stop(); err != nil {
			tb.Errorf("Serve: %v", err)
		}
	})
	return "http://" + l.Addr().String(), stop
}

// openStream serves e on a real connection and opens the dashboard stream from it.
func (e *testEnv) openStream(t *testing.T) *streamClient {
	t.Helper()
	baseURL, _ := e.startServer(t, DefaultTimeouts)
	return openStreamAt(t, baseURL)
}

func openStreamAt(t *testing.T, baseURL string) *streamClient {
	t.Helper()
	return openStreamURL(t, baseURL+"/stream/dashboard")
}

// openStreamURL opens the stream at streamURL. Each of with may change the request first.
func openStreamURL(t *testing.T, streamURL string, with ...func(*http.Request)) *streamClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = testHost
	for _, f := range with {
		f(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: status %d, Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	c := &streamClient{events: make(chan sseEvent, 64), readErr: make(chan error, 1), cancel: cancel}
	// Cleanups run last first: the client hangs up before the server stops.
	t.Cleanup(cancel)
	go func() {
		defer resp.Body.Close()
		r := bufio.NewReaderSize(resp.Body, 1<<20)
		var ev sseEvent
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				c.readErr <- err
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				// As in the SSE spec, a blank line with nothing before it dispatches nothing. datastar-go ends each
				// event with two.
				if ev.kind != "" || len(ev.data) > 0 {
					c.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = append(ev.data, strings.TrimPrefix(line, "data: "))
			}
		}
	}()
	return c
}

// seedMany adds n plain active monitors, so that IDs 1 to n exist.
func seedMany(t *testing.T, e *testEnv, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		seed(t, e.store, seedMonitor{
			question: "Question " + strconv.Itoa(i), status: "active", answer: "Answer", met: new(false),
			interval: 30, checkedAgo: 40 * time.Second, nextCheckIn: time.Hour,
		})
	}
}

func TestStreamFirstSendsTheSummaryAndEveryRow(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 8)
	ev := e.openStream(t).next(t)

	if ev.kind != "datastar-patch-elements" {
		t.Fatalf("first event is %q, want datastar-patch-elements", ev.kind)
	}
	if !ev.has("summary") || !ev.has("monitor-rows") || !ev.has("banners") {
		t.Errorf("the first event lacks the summary, the row list or the banners:\n%s", ev.html())
	}
	if want := []int64{1, 2, 3, 4, 5, 6, 7, 8}; !slices.Equal(ev.rows(), want) {
		t.Errorf("first event's rows = %v, want %v", ev.rows(), want)
	}
	if sel, mode := ev.line("selector"), ev.line("mode"); sel != "" || (mode != "" && mode != "outer") {
		t.Errorf("first event has selector %q and mode %q; want each element morphed by its id", sel, mode)
	}
}

func TestStreamSendsOnlyTheChangedRowAndTheSummary(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 8)
	stream := e.openStream(t)
	stream.next(t)

	if err := e.store.Q().SetMonitorObservation(t.Context(), db.SetMonitorObservationParams{
		LastAnswer: ns("Back in stock"), LastConditionMet: sql.NullBool{Bool: true, Valid: true}, ID: 7,
	}); err != nil {
		t.Fatal(err)
	}
	// An exploration step doesn't show on the dashboard, so it sends nothing; had it, the next event would hold row 2.
	e.bus.Publish(events.Event{Kind: events.KindExplorationStep, MonitorID: 2, At: t0})
	e.bus.Publish(events.Event{Kind: events.KindCheckFinished, MonitorID: 7, At: t0})

	ev := stream.next(t)
	if !slices.Equal(ev.rows(), []int64{7}) || !ev.has("summary") {
		t.Fatalf(
			"after check_finished for monitor 7, the event has rows %v and summary %v; want exactly row 7 and the summary",
			ev.rows(),
			ev.has("summary"),
		)
	}
	if ev.has("monitor-rows") {
		t.Error("the event re-sends the whole row list for a change to one row")
	}
	if !strings.Contains(ev.html(), "Back in stock") || !strings.Contains(ev.html(), "state-yes") {
		t.Errorf("row 7 doesn't show its new answer:\n%s", ev.html())
	}

	for _, kind := range []events.Kind{
		events.KindCheckStarted, events.KindStatusChanged, events.KindNotificationChanged,
		events.KindSpendChanged,
	} {
		e.bus.Publish(events.Event{Kind: kind, MonitorID: 3, At: t0})
		if ev := stream.next(t); !slices.Equal(ev.rows(), []int64{3}) || !ev.has("summary") {
			t.Errorf(
				"%s for monitor 3: rows %v, summary %v; want row 3 and the summary",
				kind,
				ev.rows(),
				ev.has("summary"),
			)
		}
	}
}

func TestStreamSendsOnlyTheSummaryForAnEventAboutNoMonitor(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 2)
	stream := e.openStream(t)
	stream.next(t)

	e.bus.Publish(events.Event{Kind: events.KindSpendChanged, At: t0})
	if ev := stream.next(t); len(ev.rows()) != 0 || !ev.has("summary") {
		t.Errorf(
			"spend_changed with no monitor: rows %v, summary %v; want only the summary",
			ev.rows(),
			ev.has("summary"),
		)
	}
}

func TestStreamResendsTheRowListWhenAMonitorComesOrGoes(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 3)
	stream := e.openStream(t)
	stream.next(t)

	if err := e.store.Q().DeleteMonitor(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	e.bus.Publish(events.Event{Kind: events.KindStatusChanged, MonitorID: 2, At: t0})
	ev := stream.next(t)
	if !ev.has("monitor-rows") || !slices.Equal(ev.rows(), []int64{1, 3}) {
		t.Errorf(
			"after monitor 2 was deleted: row list %v, rows %v; want the list with rows 1 and 3",
			ev.has("monitor-rows"),
			ev.rows(),
		)
	}

	id := seed(t, e.store, seedMonitor{question: "New one", status: "exploring"})
	e.bus.Publish(events.Event{Kind: events.KindStatusChanged, MonitorID: id, At: t0})
	ev = stream.next(t)
	if !ev.has("monitor-rows") || !slices.Equal(ev.rows(), []int64{1, 3, id}) {
		t.Errorf("after monitor %d was created: row list %v, rows %v; want the list with rows 1, 3 and %d",
			id, ev.has("monitor-rows"), ev.rows(), id)
	}

	// The new row is known now, so its next change is a row patch.
	e.bus.Publish(events.Event{Kind: events.KindCheckStarted, MonitorID: id, At: t0})
	if ev := stream.next(t); ev.has("monitor-rows") || !slices.Equal(ev.rows(), []int64{id}) {
		t.Errorf(
			"a change to the new monitor: row list %v, rows %v; want only its row",
			ev.has("monitor-rows"),
			ev.rows(),
		)
	}
}

func TestStreamResendsRelativeTimesEvery15Seconds(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 2)
	stream := e.openStream(t)
	first := stream.next(t)
	if !strings.Contains(first.html(), "40 sec ago") {
		t.Fatalf("first event lacks %q:\n%s", "40 sec ago", first.html())
	}
	if d := <-e.clock.started; d != 15*time.Second {
		t.Fatalf("the stream ticks every %s, want 15s", d)
	}

	e.clock.advance(time.Minute)
	e.clock.tick(t)
	ev := stream.next(t)
	for _, id := range []string{"checked-1", "checked-2", "summary"} {
		if !ev.has(id) {
			t.Errorf("the tick's event lacks #%s:\n%s", id, ev.html())
		}
	}
	if len(ev.rows()) != 0 {
		t.Errorf("the tick re-sends whole rows %v; want only their times", ev.rows())
	}
	if !strings.Contains(ev.html(), "1 min ago") {
		t.Errorf("after a minute, the tick's event lacks %q:\n%s", "1 min ago", ev.html())
	}
}

func TestStreamEndsWhenTheClientDisconnects(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 1)
	stream := e.openStream(t)
	stream.next(t)
	if n := e.bus.subscriptions(); n != 1 {
		t.Fatalf("%d subscriptions while the stream is open, want 1", n)
	}

	stream.cancel()
	deadline := time.Now().Add(5 * time.Second)
	for e.bus.subscriptions() != 0 || e.clock.stops() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("5 s after the client left: %d subscriptions, %d tickers stopped; want 0 and 1",
				e.bus.subscriptions(), e.clock.stops())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStreamOutlivesTheServerTimeouts(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 1)
	short := Timeouts{
		ReadHeader: 100 * time.Millisecond, Read: 100 * time.Millisecond,
		Write: 100 * time.Millisecond, Idle: 100 * time.Millisecond,
	}
	baseURL, _ := e.startServer(t, short)
	stream := openStreamAt(t, baseURL)
	stream.next(t)
	<-e.clock.started

	time.Sleep(400 * time.Millisecond)
	e.clock.tick(t)
	if ev := stream.next(t); !ev.has("summary") {
		t.Errorf("the tick after the timeouts sent %q", ev.html())
	}
}

func TestShutdownEndsOpenStreams(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 1)
	baseURL, stop := e.startServer(t, DefaultTimeouts)
	stream := openStreamAt(t, baseURL)
	stream.next(t)

	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	select {
	case err := <-stream.readErr:
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("the stream ended with %v, want EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was still open 5 s after the shutdown")
	}
}
