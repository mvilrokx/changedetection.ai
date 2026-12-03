package web

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// TestSeedForVisualCheck fills the database at $WEB_SEED_DB with the dashboard tests' monitors and one monitor in each
// state the monitor page tells apart. They are all timed from now, so the real app can be run on the database and
// screenshotted. The screenshot goes to screenshots/ next to the database, as in the app's data directory. It runs only
// when WEB_SEED_DB is set. Seed a database the app has already opened: at start-up the app fails explorations left
// running, the seeded one included.
func TestSeedForVisualCheck(t *testing.T) {
	path := os.Getenv("WEB_SEED_DB")
	if path == "" {
		t.Skip("set WEB_SEED_DB to a database path to seed it")
	}
	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	seedDashboardAt(t, st, now)
	ledger := spend.NewLedger(st, time.Now, events.New(), testLogger(t))
	if _, err := ledger.Record(
		t.Context(),
		nil,
		nil,
		[]spend.Attempt{{Model: "claude-haiku-5-5", CostUSD: 0.37}},
	); err != nil {
		t.Fatal(err)
	}

	shots := filepath.Join(filepath.Dir(path), "screenshots")
	if err := os.MkdirAll(shots, 0o750); err != nil {
		t.Fatal(err)
	}
	shot := filepath.Join(shots, "proposal.png")
	writeFakeScreenshot(t, shot)
	exploring, _ := seedExploringAt(t, st, now)
	proposal, _ := seedProposalAt(t, st, now, shot)
	failed := seedFailedAt(t, st, now)
	active := seedActiveAt(t, st, now)
	broken := seedBrokenAt(t, st, now)
	if err := st.Q().UpdateUserNotifyURLs(t.Context(), db.UpdateUserNotifyURLsParams{
		DefaultNotifyUrls: "ntfy://ntfy.example.com/house-alerts\ngeneric+https://hooks.example.com/notify/T0001/abcdef123456",
		ID:                store.LocalUserID,
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("exploring %d, awaiting confirmation %d, exploration failed %d, active %d, broken %d",
		exploring, proposal, failed, active, broken)
}

// writeFakeScreenshot draws a page-like PNG: a header bar, lines of text and a highlighted answer.
func writeFakeScreenshot(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1024, 640))
	fill := func(x0, y0, x1, y1 int, c color.RGBA) {
		draw.Draw(img, image.Rect(x0, y0, x1, y1), &image.Uniform{c}, image.Point{}, draw.Src)
	}
	fill(0, 0, 1024, 640, color.RGBA{255, 255, 255, 255})
	fill(0, 0, 1024, 64, color.RGBA{32, 64, 120, 255})
	for i := range 6 {
		fill(64, 120+i*40, 64+600-i*50, 136+i*40, color.RGBA{200, 200, 205, 255})
	}
	fill(64, 400, 460, 470, color.RGBA{214, 240, 220, 255})
	fill(84, 420, 300, 450, color.RGBA{30, 130, 60, 255})
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
