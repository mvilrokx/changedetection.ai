package monitor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/store/db"

	"golang.org/x/net/idna"
)

// The errors the person's actions return, for the web handlers to tell apart. Each is wrapped with the details.
var (
	ErrNotFound          = errors.New("monitor: no such monitor")
	ErrWrongStatus       = errors.New("monitor: not possible in the monitor's status")
	ErrEmptyQuestion     = errors.New("monitor: the question is empty")
	ErrEmptyCondition    = errors.New("monitor: the condition is empty")
	ErrInvalidURL        = errors.New("monitor: the URL can't be monitored")
	ErrUnresolvableHost  = errors.New("monitor: the URL's host doesn't resolve")
	ErrNonPublicHost     = errors.New("monitor: the URL's host has a non-public address")
	ErrIntervalTooShort  = errors.New("monitor: the interval is shorter than 5 minutes")
	ErrInvalidNotifyRule = errors.New("monitor: unknown notify rule")
)

const (
	minIntervalMinutes = 5

	ruleBecomesTrue = "becomes_true"

	userReason = "requested by the user"
)

// Create stores a new monitor for its owner and queues its exploration. The URL's host must resolve to public addresses only; the
// proxy checks every connection again, but refusing here tells the person why at once.
func (s *Service) Create(ctx context.Context, ownerID int64, question, rawURL string) (int64, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return 0, ErrEmptyQuestion
	}
	rawURL = strings.TrimSpace(rawURL)
	site, err := policy.SiteOf(rawURL)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if err = s.requirePublicHost(ctx, rawURL); err != nil {
		return 0, err
	}
	m, err := s.store.Q().CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  ownerID,
		Question: question, StartUrl: rawURL, Site: site.Domain, CreatedAt: ts(s.clock.Now()),
	})
	if err != nil {
		return 0, fmt.Errorf("monitor: create: %w", err)
	}
	s.publish(events.KindStatusChanged, m.ID)
	s.queue.Enqueue(ExplorationJob{MonitorID: m.ID, Kind: JobExplore, Priority: PriorityUser, Reason: "a new monitor"})
	return m.ID, nil
}

// requirePublicHost resolves the host of rawURL, which policy.SiteOf accepted, normalised the same way.
func (s *Service) requirePublicHost(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	addrs, err := s.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnresolvableHost, host, err)
	}
	for _, a := range addrs {
		if !policy.IsPublic(a) && !s.allowed(a) {
			return fmt.Errorf("%w: %s resolves to %s", ErrNonPublicHost, host, a)
		}
	}
	return nil
}

func (s *Service) allowed(a netip.Addr) bool {
	// Prefix.Contains never matches an IPv4-mapped address against an IPv4 prefix.
	a = a.Unmap()
	for _, p := range s.allowCIDRs {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Confirm starts monitoring a monitor whose exploration answered, with the condition and interval the person chose.
// The exploration's answer is the baseline, unless the person changed the condition. In that case, the judge decides
// whether the new condition holds for the recipe's extract. If the budget can't pay for that, nothing changes.
func (s *Service) Confirm(ctx context.Context, id int64, condition string, intervalMinutes int) error {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return ErrEmptyCondition
	}
	if intervalMinutes < minIntervalMinutes {
		return fmt.Errorf("%w: %d minutes", ErrIntervalTooShort, intervalMinutes)
	}
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err = requireStatus(m, "confirm", statusAwaitingConfirmation); err != nil {
		return err
	}
	baseline := Observation{Answer: m.LastAnswer.String, ConditionMet: m.LastConditionMet.Bool}
	if condition != m.Condition.String {
		if baseline, err = s.judgeCondition(ctx, m, condition); err != nil {
			return err
		}
	}
	now := s.clock.Now()
	interval := time.Duration(intervalMinutes) * time.Minute
	if err := s.store.Q().StartMonitoring(ctx, db.StartMonitoringParams{
		Condition:       nullString(condition),
		IntervalMinutes: sql.NullInt64{Int64: int64(intervalMinutes), Valid: true},
		ActiveSince:     nullString(ts(now)),
		NextCheckAt:     nullString(ts(now.Add(interval + s.jitter(interval)))),
		ID:              m.ID,
	}); err != nil {
		return fmt.Errorf("monitor %d: start monitoring: %w", m.ID, err)
	}
	s.publish(events.KindStatusChanged, m.ID)
	return s.ApplyObservation(ctx, m, baseline, SourceStartMonitoring)
}

// judgeCondition asks the judge whether condition holds for m's last extract. Its error wraps
// spend.ErrBudgetExhausted when the budget refused the call.
func (s *Service) judgeCondition(ctx context.Context, m db.Monitor, condition string) (Observation, error) {
	met, answer, err := s.judge.ConditionMet(ctx, judge.ConditionInput{
		Question: m.Question, Condition: condition, PageText: m.LastExtract.String, MonitorID: m.ID,
	})
	if err != nil {
		return Observation{}, fmt.Errorf("monitor %d: judge the condition: %w", m.ID, err)
	}
	return Observation{Answer: answer, ConditionMet: met}, nil
}

// Discard deletes a monitor that never started monitoring.
func (s *Service) Discard(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "discard", statusAwaitingConfirmation, statusExplorationFailed); err != nil {
		return err
	}
	return s.remove(ctx, m.ID)
}

func (s *Service) RetryExploration(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "retry the exploration of", statusExplorationFailed); err != nil {
		return err
	}
	if err := s.setStatus(ctx, m.ID, statusExploring); err != nil {
		return err
	}
	s.queue.Enqueue(ExplorationJob{MonitorID: m.ID, Kind: JobExplore, Priority: PriorityUser, Reason: userReason})
	return nil
}

// cancelledReason is what the explorer records for a cancelled exploration.
const cancelledReason = "cancelled"

// CancelExploration stops a new monitor's exploration, which then fails as cancelled. A running one ends that way by
// itself, through its cancelled context; one still queued never started, so its failure is recorded here.
func (s *Service) CancelExploration(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err = requireStatus(m, "cancel the exploration of", statusExploring); err != nil {
		return err
	}
	if !s.queue.CancelExploration(m.ID) {
		return nil
	}
	checkID, err := s.startCheck(ctx, m.ID, "exploration")
	if err != nil {
		return err
	}
	if err := s.setStatus(ctx, m.ID, statusExplorationFailed); err != nil {
		return err
	}
	return s.finishCheck(ctx, m.ID, checkID, outcomeFailed, cancelledReason)
}

// Pause stops scheduled checks, repairs and cross-checks. A repair that is running finishes, but leaves the monitor
// paused.
func (s *Service) Pause(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "pause", statusActive, statusBroken, statusRepairing); err != nil {
		return err
	}
	if err := s.store.Q().PauseMonitor(ctx, m.ID); err != nil {
		return fmt.Errorf("monitor %d: pause: %w", m.ID, err)
	}
	s.publish(events.KindStatusChanged, m.ID)
	return nil
}

// Resume makes a paused monitor active again, or broken if it was broken when paused and no re-explore has revived it
// since. Pausing must not be a way around broken. The stale timer starts again, and a repair that waited while the
// monitor was paused is queued.
func (s *Service) Resume(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err = requireStatus(m, "resume", statusPaused); err != nil {
		return err
	}
	q := s.store.Q()
	m, err = q.ResumeMonitor(ctx, db.ResumeMonitorParams{ActiveSince: nullString(ts(s.clock.Now())), ID: m.ID})
	if err != nil {
		return fmt.Errorf("monitor %d: resume: %w", id, err)
	}
	s.publish(events.KindStatusChanged, m.ID)
	if m.Status != statusActive || m.ConsecutiveFailures < repairAfterFailures {
		return nil
	}
	reason, err := q.LastRecipeFailure(ctx, m.ID)
	if err != nil {
		return fmt.Errorf("monitor %d: resume: find why the recipe failed: %w", m.ID, err)
	}
	s.queue.Enqueue(ExplorationJob{MonitorID: m.ID, Kind: JobRepair, Priority: PriorityRepair, Reason: reason.String})
	return nil
}

// CheckNow asks the scheduler for a routine check at its next pass, even on a paused monitor.
func (s *Service) CheckNow(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "check", statusActive, statusPaused, statusBroken); err != nil {
		return err
	}
	if err := s.store.Q().RequestCheck(ctx, m.ID); err != nil {
		return fmt.Errorf("monitor %d: request a check: %w", m.ID, err)
	}
	return nil
}

// ReExplore queues an exploration from scratch. The monitor keeps its status and recipe until it answers.
func (s *Service) ReExplore(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "re-explore", statusActive, statusPaused, statusBroken); err != nil {
		return err
	}
	s.queue.Enqueue(ExplorationJob{MonitorID: m.ID, Kind: JobReexplore, Priority: PriorityUser, Reason: userReason})
	return nil
}

// confirmedStatuses are those of a monitor that monitoring has started for.
var confirmedStatuses = []string{statusActive, statusPaused, statusRepairing, statusBroken}

// EditCondition changes the condition, and the judge's verdict on the last extract becomes the baseline. If the
// budget can't pay for the verdict, nothing changes.
func (s *Service) EditCondition(ctx context.Context, id int64, condition string) error {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return ErrEmptyCondition
	}
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err = requireStatus(m, "edit the condition of", confirmedStatuses...); err != nil {
		return err
	}
	baseline, err := s.judgeCondition(ctx, m, condition)
	if err != nil {
		return err
	}
	if err := s.store.Q().
		SetCondition(ctx, db.SetConditionParams{Condition: nullString(condition), ID: m.ID}); err != nil {
		return fmt.Errorf("monitor %d: store the condition: %w", m.ID, err)
	}
	return s.ApplyObservation(ctx, m, baseline, SourceEditCondition)
}

// UpdateSettings stores the interval and where to send notifications. overrideURLs holds one notification URL per
// line; empty means the default URLs. A new interval counts from now.
func (s *Service) UpdateSettings(ctx context.Context, id int64, intervalMinutes int, notifyRule string, muted bool,
	overrideURLs string,
) error {
	if intervalMinutes < minIntervalMinutes {
		return fmt.Errorf("%w: %d minutes", ErrIntervalTooShort, intervalMinutes)
	}
	if notifyRule != ruleBecomesTrue && notifyRule != ruleAnyChange {
		return fmt.Errorf("%w: %q", ErrInvalidNotifyRule, notifyRule)
	}
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	if err := requireStatus(m, "change the settings of", confirmedStatuses...); err != nil {
		return err
	}
	q := s.store.Q()
	overrideURLs = strings.TrimSpace(overrideURLs)
	if err := q.UpdateMonitorPreferences(ctx, db.UpdateMonitorPreferencesParams{
		IntervalMinutes:    sql.NullInt64{Int64: int64(intervalMinutes), Valid: true},
		NotifyRule:         notifyRule,
		Muted:              muted,
		NotifyOverrideUrls: sql.NullString{String: overrideURLs, Valid: overrideURLs != ""},
		ID:                 m.ID,
	}); err != nil {
		return fmt.Errorf("monitor %d: store the settings: %w", m.ID, err)
	}
	if int64(intervalMinutes) != m.IntervalMinutes.Int64 {
		interval := time.Duration(intervalMinutes) * time.Minute
		if err := q.SetNextCheckAt(ctx, db.SetNextCheckAtParams{
			NextCheckAt: nullString(ts(s.clock.Now().Add(interval + s.jitter(interval)))), ID: m.ID,
		}); err != nil {
			return fmt.Errorf("monitor %d: reschedule: %w", m.ID, err)
		}
	}
	s.publish(events.KindStatusChanged, m.ID)
	return nil
}

// Delete removes the monitor, its checks, recipes, notifications and screenshots. Its spend stays in the ledger.
func (s *Service) Delete(ctx context.Context, id int64) error {
	m, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	return s.remove(ctx, m.ID)
}

// remove deletes the monitor's rows, then its screenshot files. A file that is already gone is fine.
func (s *Service) remove(ctx context.Context, id int64) error {
	q := s.store.Q()
	paths, err := q.ListCheckScreenshots(ctx, id)
	if err != nil {
		return fmt.Errorf("monitor %d: list the screenshots: %w", id, err)
	}
	if err := q.DeleteMonitor(ctx, id); err != nil {
		return fmt.Errorf("monitor %d: delete: %w", id, err)
	}
	s.publish(events.KindStatusChanged, id)
	var errs []error
	for _, p := range paths {
		if err := os.Remove(p.String); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("monitor %d: remove a screenshot: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) get(ctx context.Context, id int64) (db.Monitor, error) {
	m, err := s.store.Q().GetMonitor(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("%w: %d", ErrNotFound, id)
	}
	if err != nil {
		return m, fmt.Errorf("monitor %d: %w", id, err)
	}
	return m, nil
}

func requireStatus(m db.Monitor, action string, allowed ...string) error {
	if slices.Contains(allowed, m.Status) {
		return nil
	}
	return fmt.Errorf("%w: can't %s monitor %d while it is %s", ErrWrongStatus, action, m.ID, m.Status)
}
