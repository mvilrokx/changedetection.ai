package notify

import (
	"strings"
	"testing"
)

func TestRedactSlackWebhookError(t *testing.T) {
	text := `failed to send slack notification: failed to invoke webhook: Post "https://hooks.slack.com/services/T0/B0/SECRET": dial tcp: lookup hooks.slack.com: no such host`
	want := `failed to send slack notification: failed to invoke webhook: Post "https://hooks.slack.com/***": dial tcp: lookup hooks.slack.com: no such host`

	got := Redact(text, []string{"slack://hook:T0-B0-SECRET@webhook"})

	if got != want {
		t.Errorf("Redact =\n%s\nwant\n%s", got, want)
	}
}

func TestRedactSMTPCredentials(t *testing.T) {
	url := "smtp://user:pass@mail.example.com:587/?from=alerts@example.com&to=me@example.com"
	text := "error initializing router services: dial " + url + ": connection refused"

	got := Redact(text, []string{url})

	if strings.Contains(got, "pass") || strings.Contains(got, "user") {
		t.Errorf("Redact = %q, still has the credentials", got)
	}
	if !strings.Contains(got, "smtp://***@mail.example.com:587/***") {
		t.Errorf("Redact = %q, want the scheme and host kept as smtp://***@mail.example.com:587/***", got)
	}
}

func TestRedactShoutrrrURLInText(t *testing.T) {
	got := Redact("cannot send to slack://hook:T0-B0-SECRET@webhook now", []string{"slack://hook:T0-B0-SECRET@webhook"})

	if want := "cannot send to slack://***@webhook/*** now"; got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
}

func TestRedactEveryConfiguredURL(t *testing.T) {
	urls := []string{
		"telegram://110201543:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw@telegram?chats=@alerts",
		"gotify://gotify.example.com/AbCdEfGh123456",
	}
	// Telegram and Gotify echo a bad token outside any URL.
	text := "invalid telegram token 110201543:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\n" +
		`invalid gotify token "AbCdEfGh123456"` + "\n" +
		`Post "https://gotify.example.com/message?token=AbCdEfGh123456": EOF`

	got := Redact(text, urls)

	for _, secret := range []string{"110201543", "AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "AbCdEfGh123456"} {
		if strings.Contains(got, secret) {
			t.Errorf("Redact = %q, still has %q", got, secret)
		}
	}
	if !strings.Contains(got, `Post "https://gotify.example.com/***": EOF`) {
		t.Errorf("Redact = %q, want the request URL kept as https://gotify.example.com/***", got)
	}
}

func TestRedactLeavesTextWithoutSecretsAlone(t *testing.T) {
	for _, text := range []string{
		"dial tcp: lookup ntfy.sh: no such host",
		`Get "https://ntfy.sh": EOF`,
		"server returned response status code 500 Internal Server Error",
	} {
		if got := Redact(text, []string{"ntfy://ntfy.sh/my-alerts", ""}); got != text {
			t.Errorf("Redact(%q) = %q, want it unchanged", text, got)
		}
	}
}

func TestRedactAnyURLPath(t *testing.T) {
	got := Redact(`Post "https://ntfy.sh/my-alerts": EOF`, nil)

	if want := `Post "https://ntfy.sh/***": EOF`; got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
}
