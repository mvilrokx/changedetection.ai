package components

import "fmt"

// MonitorView is everything a monitor's page shows. Exactly one of Exploring, Proposal, Failure and Monitoring is set,
// by the monitor's status. Its strings are ready to print; page-derived ones go only into element content.
type MonitorView struct {
	Header     MonitorHeader
	Exploring  *Exploring
	Proposal   *Proposal
	Failure    *Failure
	Monitoring *Monitoring
}

type MonitorHeader struct {
	ID          int64
	Question    string
	Site        string
	StartURL    string
	Status      string
	StatusLabel string
	Stale       bool
	// Met, Answer and Condition are set once monitoring has started.
	Met       Met
	Answer    string
	Condition string
}

type Exploring struct {
	ID   int64
	Feed Feed
	// Cost is the exploration's cost so far, like "$0.08".
	Cost string
}

type Feed struct {
	// Queued is set while the exploration waits for its turn.
	Queued bool
	Steps  []FeedStep
}

type FeedStep struct {
	// At is the time since the exploration started, like "1:05".
	At   string
	Text string
}

// Proposal is what a new monitor's exploration found, for the person to confirm.
type Proposal struct {
	ID              int64
	Answer          string
	Met             Met
	Condition       string
	IntervalMinutes int64
	IntervalReason  string
	// ScreenshotURL is empty when the exploration saved no screenshot.
	ScreenshotURL string
	RecipeURL     string
	RecipeJS      string
}

type Failure struct {
	ID int64
	// Reason is a sentence for the person.
	Reason string
}

type Monitoring struct {
	ID        int64
	Timeline  []TimelineEntry
	LastCheck LastCheck
	// Cost is this month's AI cost for the monitor, like "$0.42".
	Cost      string
	Settings  MonitorSettings
	Condition string

	CanCheck, CanPause, CanResume, CanReexplore bool
}

// TimelineEntry is one thing that happened to a monitor, or a run of routine checks that are alike.
type TimelineEntry struct {
	When string
	// Tone styles the entry: change, ok, error or quiet.
	Tone   string
	Title  string
	Met    Met
	Detail string
	Note   string
	Error  string
}

type LastCheck struct {
	// Summary reads like "Routine check · 3m ago · took 4s · No change", or "Never checked".
	Summary string
	Answer  string
	Error   string
	// Next says when the next check runs, or why none is scheduled.
	Next string
}

type MonitorSettings struct {
	ID              int64
	IntervalMinutes int64
	NotifyRule      string
	Muted           bool
	OverrideURLs    string
}

// The Datastar expressions below are built from IDs and our own text only.

func post(id int64, action string) string { return fmt.Sprintf("@post('/monitors/%d/%s')", id, action) }

// formPost sends the closest form's fields, form-encoded. That way, page-derived values such as the condition never
// pass through a signal or an expression.
func formPost(id int64, action string) string {
	return fmt.Sprintf("@post('/monitors/%d/%s', {contentType: 'form'})", id, action)
}

func confirmPost(question string, id int64, action string) string {
	return fmt.Sprintf("confirm('%s') && %s", question, post(id, action))
}

func monitorStream(id int64) string {
	return fmt.Sprintf("@get('/stream/monitors/%d', {retry: 'always', retryMaxCount: Infinity})", id)
}
