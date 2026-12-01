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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if err := (ShoutrrrSender{}).Send(url, "Gold Pro in stock", "It is in stock now."); err != nil {
		t.Fatalf("Send: %v", err)
	}

	if got["title"] != "Gold Pro in stock" || got["message"] != "It is in stock now." {
		t.Errorf("webhook got %v, want the title and the message", got)
	}
}

func TestShoutrrrSenderReturnsTheFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	err := (ShoutrrrSender{}).Send("generic+"+srv.URL+"/hook", "t", "m")

	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("Send to a server answering 500 = %v, want an error naming the status", err)
	}
}
