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

// MonitorHeader is the monitor's question and the answer card's verdict, which every status shows.
type MonitorHeader struct {
	ID       int64
	Question string
	Site     string
	StartURL string
	Status   string
	Verdict  Verdict
	Health   Health
	// Title says what the answer state means, like "The condition is met". Detail says how fresh it is, like "Last
	// confirmed 3 hours ago", or is empty.
	Title  string
	Detail string
	// Answer is the current, proposed or last known answer. AnswerLabel says which when it isn't the current one.
	Answer      string
	AnswerLabel string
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

// Proposal is what a new monitor's exploration found, for the person to confirm. The header shows the answer.
type Proposal struct {
	ID              int64
	Condition       string
	IntervalMinutes int64
	IntervalReason  string
	// Extract is the text the recipe read from the page. Each routine check reads it again and compares it.
	Extract string
	// ScreenshotURL is empty when the exploration saved no screenshot, for example of a data feed.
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
	Facts     Facts
	Settings  MonitorSettings
	Condition string
	// Broken shows why the monitor needs a re-explore, beside its answer.
	Broken bool

	CanCheck, CanPause, CanResume, CanReexplore bool
}

// Facts are the answer card's footer.
type Facts struct {
	// NextCheck reads like "in 12 min", or says why none is scheduled.
	NextCheck string
	Schedule  string
	// Cost is this month's AI cost for the monitor, like "$0.42".
	Cost string
}

// TimelineEntry is one thing that happened to a monitor, or a run of routine checks that are alike.
type TimelineEntry struct {
	When string
	// Tone styles the entry: change, ok, error or quiet. Icon is the name of its icon.
	Tone   string
	Icon   string
	Title  string
	Met    Met
	Detail string
	Note   string
	Error  string
}

// LastCheck is the newest check, in plain words, with the technical reason behind a disclosure.
type LastCheck struct {
	// Tone styles the outcome: same, changed, met, failed, warn or running. It is empty when there is no check.
	Tone    string
	Outcome string
	// Summary says what the check found. Meta says which check it was and when, like "Routine check, 3 min ago".
	Summary string
	Meta    string
	Answer  string
	Error   string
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
