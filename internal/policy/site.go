package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Site is the registrable domain a monitor is locked to, normalised, e.g. "firewalla.com".
type Site struct{ Domain string }

var (
	schemePrefix = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)
	// A browser parses a host whose last label is a decimal or 0x-hex number as an IPv4 address.
	// So "127.1" and "0x7f000001" are IP addresses too (the URL Standard's "ends in a number").
	ipv4Number = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
)

// SiteOf returns the site of an http(s) URL. It does not resolve the host; that is the caller's job.
func SiteOf(rawURL string) (Site, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return Site{}, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Site{}, fmt.Errorf("policy: %q is not an http(s) URL", rawURL)
	}
	host, err := normalizeHost(u.Hostname())
	if err != nil {
		return Site{}, fmt.Errorf("policy: %q: %w", rawURL, err)
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return Site{}, fmt.Errorf("policy: %q: %w", rawURL, err)
	}
	return Site{Domain: domain}, nil
}

// Allows reports whether rawURL is an http(s) URL on the site, read the way a browser reads it.
// about:blank is not on any site; the browser driver allows it separately.
func (s Site) Allows(rawURL string) bool {
	if !schemePrefix.MatchString(rawURL) {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(strings.ReplaceAll(rawURL, `\`, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host, err := normalizeHost(u.Hostname())
	if err != nil {
		return false
	}
	return host == s.Domain || strings.HasSuffix(host, "."+s.Domain)
}

// normalizeHost makes every spelling of a host compare equal, and refuses IP addresses because the site lock
// works on domain names only.
func normalizeHost(host string) (string, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// Checked before IDNA, which would reject an IPv6 address with a less helpful error.
	if _, err := netip.ParseAddr(host); err == nil {
		return "", fmt.Errorf("host %q is an IP address", host)
	}
	host, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return "", err
	}
	if host == "" {
		return "", errors.New("empty host")
	}
	// Checked after IDNA, which maps forms such as fullwidth digits to ASCII the same way a browser does.
	if ipv4Number.MatchString(host[strings.LastIndexByte(host, '.')+1:]) {
		return "", fmt.Errorf("host %q is an IP address", host)
	}
	return host, nil
}
