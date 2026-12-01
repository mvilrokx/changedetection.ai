package events

import (
	"slices"
	"sync"
	"testing"
	"time"
)

// receive takes the next buffered event without waiting: Publish enqueues
// synchronously, so an event that isn't buffered yet was never delivered.
func receive(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case e, ok := <-ch:
		if !ok {
			t.Fatal("channel closed, want an event")
		}
		return e
	default:
		t.Fatal("no event buffered")
		return Event{}
	}
}

func TestPublishReachesEverySubscriber(t *testing.T) {
	b := New()
	var chans []<-chan Event
	for range 3 {
		ch, cancel := b.Subscribe()
		t.Cleanup(cancel)
		chans = append(chans, ch)
	}

	want := Event{Kind: KindCheckFinished, MonitorID: 7, At: time.Now()}
	b.Publish(want)

	for i, ch := range chans {
		if got := receive(t, ch); got != want {
			t.Errorf("subscriber %d got %+v, want %+v", i, got, want)
		}
	}
}

func TestUnsubscribeClosesChannel(t *testing.T) {
	b := New()
	ch, cancel := b.Subscribe()

	cancel()
	b.Publish(Event{Kind: KindSpendChanged, At: time.Now()})
	cancel()

	select {
	case e, ok := <-ch:
		if ok {
			t.Fatalf("got %+v after unsubscribing, want a closed channel", e)
		}
	default:
		t.Fatal("channel not closed after unsubscribing")
	}
}

func TestSlowSubscriberKeepsNewestEvents(t *testing.T) {
	const n = 1000
	b := New()
	slow, cancelSlow := b.Subscribe()
	t.Cleanup(cancelSlow)
	fast, cancelFast := b.Subscribe()
	t.Cleanup(cancelFast)

	var fastGot []int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range n {
			b.Publish(Event{Kind: KindCheckFinished, MonitorID: int64(i + 1), At: time.Now()})
			// The fast reader drains after every publish, so it never falls behind.
			select {
			case e := <-fast:
				fastGot = append(fastGot, e.MonitorID)
			default:
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publishing 1,000 events blocked on the slow subscriber")
	}

	var wantFast []int64
	for i := range n {
		wantFast = append(wantFast, int64(i+1))
	}
	if !slices.Equal(fastGot, wantFast) {
		t.Errorf("fast reader got %d events, want all %d in order", len(fastGot), n)
	}

	for want := int64(n - bufferSize + 1); want <= n; want++ {
		if got := receive(t, slow).MonitorID; got != want {
			t.Fatalf("slow subscriber got event %d, want %d", got, want)
		}
	}
	select {
	case e := <-slow:
		t.Fatalf("slow subscriber holds extra event %d, want exactly the newest %d", e.MonitorID, bufferSize)
	default:
	}
}

func TestConcurrentUse(_ *testing.T) {
	b := New()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 500 {
				b.Publish(Event{Kind: KindExplorationStep, MonitorID: int64(i), At: time.Now()})
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			for range 50 {
				ch, cancel := b.Subscribe()
				select {
				case <-ch:
				default:
				}
				var both sync.WaitGroup
				both.Go(cancel)
				both.Go(cancel)
				both.Wait()
				for range ch {
				}
			}
		})
	}
	wg.Wait()
}
