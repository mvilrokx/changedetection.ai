package components

// Met is the answer state: whether the monitor's condition is met.
type Met int

const (
	MetUnknown Met = iota
	MetYes
	MetNo
)

// Verdict is the answer state that a row or a monitor's page shows, as a word, an icon and a colour.
type Verdict struct {
	Met Met
	// Proposed is set while Claude's first answer waits for the person's review, so that it never reads as confirmed.
	Proposed bool
	// Note qualifies the state, like "Proposed" or "Last answer". It is empty for a current answer.
	Note string
}

// The kinds of health. Each has its own style and icon.
const (
	HealthActive       = "active"
	HealthPaused       = "paused"
	HealthBroken       = "broken"
	HealthReview       = "review"
	HealthExploring    = "exploring"
	HealthRepairing    = "repairing"
	HealthFailed       = "failed"
	HealthStale        = "stale"
	HealthNotifyFailed = "notify"
)

// Health is the monitor's own state, kept apart from its answer. Only the kinds that need the person stand out.
type Health struct {
	Kind  string
	Label string
	// Detail is a short line under the label, or empty.
	Detail string
}

// Mark is one check in a row's tally strip.
type Mark int

const (
	MarkSame Mark = iota
	MarkChanged
	MarkMet
	MarkFailed
)

// Tally is a row's recent finished checks, oldest first, and a sentence that says the same for screen readers.
type Tally struct {
	Marks []Mark
	Label string
}
