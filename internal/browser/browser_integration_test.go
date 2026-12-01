//go:build integration

package browser

import (
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
)

// targetIDs lists every target the browser has, such as the blank tab it starts with.
func targetIDs(t *testing.T, b *Browser) map[target.ID]bool {
	t.Helper()
	res, err := cdp.Call(t.Context(), b.cdpBrowser(), target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatalf("Target.getTargets: %v", err)
	}
	ids := map[target.ID]bool{}
	for _, info := range res.TargetInfos {
		ids[info.TargetID] = true
	}
	return ids
}

func TestHealthyOnALiveBrowser(t *testing.T) {
	if !connect(t).Healthy(t.Context()) {
		t.Error("Healthy = false on a live browser, want true")
	}
}

func TestRecycleRestartsTheBrowser(t *testing.T) {
	b := connect(t)
	// A second connection, which loses its browser without having asked for it, as after a crash.
	bystander := connect(t)
	before := targetIDs(t, b)
	if len(before) == 0 {
		t.Fatal("the browser lists no targets before the recycle, so their absence afterwards would prove nothing")
	}

	start := time.Now()
	if err := b.Recycle(t.Context()); err != nil {
		t.Fatalf("Recycle: %v", err)
	}
	t.Logf("recycled in %s", time.Since(start).Round(time.Millisecond))
	if !b.Healthy(t.Context()) {
		t.Error("Healthy = false after Recycle, want true")
	}
	for id := range targetIDs(t, b) {
		if before[id] {
			t.Errorf("target %s is still listed after Recycle, so the browser did not restart", id)
		}
	}
	s := newSession(t, b)
	navigate(t, s, testPage)
	if got := eval(t, s, "document.title"); got != "monitor test page" {
		t.Errorf("after Recycle, document.title = %#v, want %q", got, "monitor test page")
	}

	if err := bystander.WaitHealthy(t.Context(), 60*time.Second); err != nil {
		t.Fatalf("WaitHealthy on a connection to the old browser: %v", err)
	}
	other := newSession(t, bystander)
	navigate(t, other, testPage)
}

func TestRecycleRefusesWhileASessionIsOpen(t *testing.T) {
	b := connect(t)
	s := newSession(t, b)
	navigate(t, s, testPage)
	before := targetIDs(t, b)

	if err := b.Recycle(t.Context()); err == nil {
		t.Fatal("Recycle with a session open succeeded, want an error")
	}
	if got := eval(t, s, "document.title"); got != "monitor test page" {
		t.Errorf("after the refused Recycle, document.title = %#v, want %q", got, "monitor test page")
	}
	if !b.Healthy(t.Context()) {
		t.Error("Healthy = false after the refused Recycle, want true")
	}
	after := targetIDs(t, b)
	for id := range before {
		if !after[id] {
			t.Errorf("target %s is gone after the refused Recycle", id)
		}
	}
}
