package web

import "sync"

// BrowserState is what the app last learned about the browser container.
type BrowserState int

const (
	// BrowserConnecting is the state before the first try to connect has ended. It shows no banner, so a
	// start-up that connects at once doesn't flash one.
	BrowserConnecting BrowserState = iota
	BrowserConnected
	BrowserUnreachable
)

// Health is what the start-up banners show. The app sets it; pages read it.
type Health struct {
	aiEnabled bool

	mu      sync.Mutex
	browser BrowserState
}

// NewHealth returns the state of an app whose AI features are on when aiEnabled. aiEnabled is fixed at start-up because
// the API key is read once.
func NewHealth(aiEnabled bool) *Health { return &Health{aiEnabled: aiEnabled} }

func (h *Health) AIEnabled() bool { return h.aiEnabled }

func (h *Health) SetBrowser(s BrowserState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.browser = s
}

func (h *Health) Browser() BrowserState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.browser
}
