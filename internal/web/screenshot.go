package web

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

// screenshot serves the screenshot of the check in the "check" parameter, which must belong to the monitor in the
// path. Anything else is 404, and so is a stored path outside the screenshot directory.
func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	checkID, err := strconv.ParseInt(r.URL.Query().Get("check"), 10, 64)
	if !ok || err != nil || checkID <= 0 {
		http.NotFound(w, r)
		return
	}
	c, err := s.store.GetCheck(r.Context(), checkID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (c.MonitorID != id || !c.ScreenshotPath.Valid)) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "web: read a screenshot's check", "check", checkID, "err", err)
		http.Error(
			w,
			"The screenshot couldn't be loaded. The app's log has the details.",
			http.StatusInternalServerError,
		)
		return
	}
	f, err := s.openScreenshot(c.ScreenshotPath.String)
	if err != nil {
		s.log.WarnContext(r.Context(), "web: refused a screenshot", "monitor", id, "check", checkID, "err", err)
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.log.ErrorContext(r.Context(), "web: read a screenshot", "check", checkID, "err", err)
		http.Error(
			w,
			"The screenshot couldn't be loaded. The app's log has the details.",
			http.StatusInternalServerError,
		)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// openScreenshot opens path only when it lies inside the screenshot directory. [os.Root] also refuses a symlink that
// leads out of it, so the store can't be used to read any other file.
func (s *Server) openScreenshot(path string) (*os.File, error) {
	dir, err := filepath.Abs(s.screenshotDir)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(dir, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%s is outside %s", path, dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}
