package notify

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// anyURL matches a URL in error text. net/http quotes the request URL in its errors, so a quote ends one, and
// punctuation at the end belongs to the sentence, as in "<url>: connection refused".
var anyURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]*[^\s"'<>.,:;!?)]`)

// minSecretLen keeps short URL parts such as "hook" or "v1" from being scrubbed out of ordinary words. The tokens
// that services echo outside a URL are far longer.
const minSecretLen = 6

// Redact removes the secrets in notification URLs from text. Every URL in text keeps only its scheme and host,
// whichever service it belongs to, because shoutrrr's errors show the services' own HTTPS URLs, which carry the same
// tokens as the configured URLs in a different form. The credentials, path segments and query values of each
// configured URL are also removed wherever they appear, because some services repeat a bad token on its own.
func Redact(text string, urls []string) string {
	var secrets []string
	for _, u := range urls {
		if strings.Contains(u, "://") {
			text = strings.ReplaceAll(text, u, redactURL(u))
		}
		secrets = append(secrets, secretParts(u)...)
	}
	text = anyURL.ReplaceAllStringFunc(text, redactURL)
	// Longest first, so that a secret containing another is removed whole.
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, s := range secrets {
		text = strings.ReplaceAll(text, s, "***")
	}
	return text
}

// redactURL keeps the scheme and host of u and replaces its credentials, path, query and fragment with ***.
func redactURL(u string) string {
	scheme, rest, _ := strings.Cut(u, "://")
	authority, tail := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority, tail = rest[:i], rest[i:]
	}
	host := authority
	i := strings.LastIndex(authority, "@")
	if i >= 0 {
		host = authority[i+1:]
	}
	if i < 0 && (tail == "" || tail == "/") {
		return u
	}
	out := scheme + "://"
	if i >= 0 {
		out += "***@"
	}
	return out + host + "/***"
}

// secretParts returns the parts of a configured URL that can hold a token, decoded as the services print them.
func secretParts(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		// shoutrrr can't build a sender from a URL that doesn't parse, so only the literal URL can show up in an
		// error, and Redact replaces that.
		return nil
	}
	var parts []string
	if u.User != nil {
		parts = append(parts, u.User.Username())
		if p, ok := u.User.Password(); ok {
			parts = append(parts, p)
		}
	}
	parts = append(parts, strings.Split(u.Path, "/")...)
	for _, values := range u.Query() {
		parts = append(parts, values...)
	}
	return slices.DeleteFunc(parts, func(p string) bool { return len(p) < minSecretLen })
}
