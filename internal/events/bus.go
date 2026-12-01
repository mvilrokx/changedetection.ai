// Package events is the in-process bus that tells open SSE streams what changed.
package events

import (
	"sync"
	"time"
)

type Kind string

const (
	KindCheckStarted        Kind = "check_started"
	KindCheckFinished       Kind = "check_finished"
	KindStatusChanged       Kind = "status_changed"
	KindExplorationStep     Kind = "exploration_step"
	KindNotificationChanged Kind = "notification_changed"
	KindSpendChanged        Kind = "spend_changed"
)

// Event says only what changed: streams re-read the state from the store.
type Event struct {
	Kind      Kind
	MonitorID int64 // 0 when the event isn't about one monitor
	At        time.Time
}

const bufferSize = 64

type Bus struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func New() *Bus { return &Bus{subs: make(map[chan Event]struct{})} }

// Publish never blocks. A subscriber whose buffer is full loses its oldest
// event, which is safe because streams re-render whole pieces from the store.
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
			select {
			case <-ch:
			default:
			}
			// Only Publish sends, under the lock, so there is room now.
			ch <- e
		}
	}
}

// Subscribe returns the event channel and a function that unsubscribes and
// closes it. The function is safe to call more than once.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, bufferSize)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()

	unsubscribe := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			// Closing under the lock means no Publish can be sending to ch.
			close(ch)
		}
	}
	return ch, unsubscribe
}
