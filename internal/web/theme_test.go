package web

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"golang.org/x/net/html"
)

// getWithTheme GETs path with the theme cookie set to theme, or with no cookie when theme is empty.
func getWithTheme(t *testing.T, e *testEnv, path, theme string) *html.Node {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = testHost
	if theme != "" {
		req.AddCookie(&http.Cookie{Name: "theme", Value: theme})
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, rec.Code, rec.Body)
	}
	return parse(t, rec.Body.String())
}

func TestEveryPageUsesTheThemeFromItsCookie(t *testing.T) {
	e := newEnv(t)
	id := seed(t, e.store, seedMonitor{question: "Is it in stock?", status: "active", answer: "No", interval: 60})
	for _, path := range []string{"/", "/settings", "/monitors/new", "/monitors/" + itoa(id)} {
		for cookie, want := range map[string]string{
			"light": "light",
			"dark":  "dark",
			// No choice, or System, leaves the attribute off, so the device's setting applies.
			"":       "",
			"system": "",
			// The cookie comes from the browser, so anything else is ignored.
			"dark><b>": "",
		} {
			doc := getWithTheme(t, e, path, cookie)
			root := elements(doc, func(n *html.Node) bool { return n.Data == "html" })[0]
			got, set := attrOK(root, "data-theme")
			if got != want || set != (want != "") {
				t.Errorf(
					"GET %s with theme cookie %q: data-theme = %q (set: %t), want %q",
					path,
					cookie,
					got,
					set,
					want,
				)
			}
		}
	}
}

func TestSettingsPageOffersSystemLightAndDarkWithTheCurrentOneChecked(t *testing.T) {
	e := newEnv(t)
	for cookie, want := range map[string]string{"": "system", "light": "light", "dark": "dark"} {
		doc := getWithTheme(t, e, "/settings", cookie)
		group := element(doc, "theme-choice")
		if group == nil {
			t.Fatal("the settings page has no theme choice")
		}
		if attr(group, "role") != "radiogroup" || attr(group, "aria-labelledby") != "theme-title" {
			t.Errorf("the theme choice isn't a radio group named by its heading: role %q, aria-labelledby %q",
				attr(group, "role"), attr(group, "aria-labelledby"))
		}
		if attr(group, "data-on:change") == "" {
			t.Error("picking a theme does nothing: the group has no change handler")
		}
		radios := elements(group, func(n *html.Node) bool { return n.Data == "input" && attr(n, "type") == "radio" })
		var values, checked []string
		for _, r := range radios {
			values = append(values, attr(r, "value"))
			if _, on := attrOK(r, "checked"); on {
				checked = append(checked, attr(r, "value"))
			}
		}
		if !slices.Equal(values, []string{"system", "light", "dark"}) {
			t.Errorf("theme choices = %v, want system, light, dark", values)
		}
		if !slices.Equal(checked, []string{want}) {
			t.Errorf("with theme cookie %q, checked = %v, want %s", cookie, checked, want)
		}
	}
}
