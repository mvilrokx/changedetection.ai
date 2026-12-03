package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateURLAccepts(t *testing.T) {
	for _, url := range []string{"ntfy://ntfy.sh/topic", "generic+https://example.com/hook"} {
		if err := ValidateURL(url); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want nil", url, err)
		}
	}
}

func TestValidateURLRejects(t *testing.T) {
	for _, url := range []string{"nope://x", "", "  "} {
		if err := ValidateURL(url); err == nil {
			t.Errorf("ValidateURL(%q) = nil, want an error", url)
		}
	}
}

func TestValidateURLRedactsItsError(t *testing.T) {
	// Telegram's error repeats the malformed token.
	err := ValidateURL("telegram://BadToken123:secretpart@telegram?chats=@alerts")
	if err == nil {
		t.Fatal("ValidateURL(a malformed Telegram token) = nil, want an error")
	}
	if strings.Contains(err.Error(), "BadToken123") || strings.Contains(err.Error(), "secretpart") {
		t.Errorf("ValidateURL error = %q, still has the token", err)
	}
}

// The webhook is a local test server, so nothing leaves the machine.
func TestShoutrrrSenderSendsTitleAndMessage(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("body %q is not JSON: %v", body, err)
		}
	}))
	defer srv.Close()

	url := "generic://" + strings.TrimPrefix(srv.URL, "http://") + "/hook?template=json&disabletls=yes"
	if err := (ShoutrrrSender{}).Send(
		url,
		Message{Title: "Gold Pro in stock", Body: "It is in stock now."},
	); err != nil {
		t.Fatalf("Send: %v", err)
	}

	if got["title"] != "Gold Pro in stock" || got["message"] != "It is in stock now." {
		t.Errorf("webhook got %v, want the title and the message", got)
	}
}

func TestShoutrrrSenderReturnsTheFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	err := (ShoutrrrSender{}).Send("generic+"+srv.URL+"/hook", Message{Title: "t", Body: "m"})

	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("Send to a server answering 500 = %v, want an error naming the status", err)
	}
}

// ntfyHeaders sends msg to a stand-in ntfy server and returns the Title, Click and Actions headers it got.
func ntfyHeaders(t *testing.T, msg Message) (string, string, string) {
	t.Helper()
	var click, actions, title string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		click, actions, title = r.Header.Get("Click"), r.Header.Get("Actions"), r.Header.Get("Title")
		_, _ = w.Write([]byte(`{"id":"x","event":"message"}`))
	}))
	defer srv.Close()
	url := "ntfy://" + strings.TrimPrefix(srv.URL, "http://") + "/alerts?scheme=http"
	if err := (ShoutrrrSender{}).Send(url, msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	return title, click, actions
}

// An ntfy alert opens the watched page when it is tapped. Not every ntfy app opens anything on a tap, so the page also
// gets the first button, and the monitor in the app the second.
func TestShoutrrrSenderMakesAnNtfyAlertOpenThePage(t *testing.T) {
	title, click, actions := ntfyHeaders(t, Message{
		Title: "Gold Pro in stock", Body: "It is in stock now.",
		Page: "https://firewalla.com/products/gold-pro", App: "http://192.168.1.50:9999/monitors/3",
	})
	want := "view, Open the page, https://firewalla.com/products/gold-pro; " +
		"view, Open in the app, http://192.168.1.50:9999/monitors/3"
	if title != "Gold Pro in stock" || click != "https://firewalla.com/products/gold-pro" || actions != want {
		t.Errorf("ntfy got Title %q, Click %q, Actions %q; want the title, the page, and buttons %q",
			title, click, actions, want)
	}
}

// ntfy's short form for buttons separates its fields with commas and the buttons with semicolons. A page address with
// either gets no button, so it can't break the others; tapping the alert still opens it.
func TestShoutrrrSenderLeavesOutAPageButtonThatNtfyCantParse(t *testing.T) {
	for _, page := range []string{"https://shop.example.com/item?ids=1,2", "https://shop.example.com/item;jsessionid=x"} {
		_, click, actions := ntfyHeaders(t, Message{
			Title: "t", Body: "m", Page: page, App: "http://192.168.1.50:9999/monitors/3",
		})
		if click != page || actions != "view, Open in the app, http://192.168.1.50:9999/monitors/3" {
			t.Errorf("page %q: Click %q, Actions %q; want the page as Click and only the app button", page, click,
				actions)
		}
	}
}

// Other services get the title and the message as before: the page's address is no setting of theirs.
func TestShoutrrrSenderLeavesTheLinksOutForOtherServices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	url := "generic://" + strings.TrimPrefix(srv.URL, "http://") + "/hook?template=json&disabletls=yes"
	err := (ShoutrrrSender{}).Send(url, Message{
		Title: "t", Body: "m", Page: "https://firewalla.com/", App: "http://192.168.1.50:9999/monitors/3",
	})
	if err != nil {
		t.Errorf("Send to a generic webhook with links = %v, want nil", err)
	}
}
