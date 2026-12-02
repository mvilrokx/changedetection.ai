package policy

import "testing"

func TestSiteOf(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{"plain", "https://firewalla.com/products/x", "firewalla.com"},
		{"http", "http://shop.firewalla.com/", "firewalla.com"},
		{"case and trailing dot", "https://WWW.Firewalla.COM./x", "firewalla.com"},
		{"uppercase scheme", "HTTPS://firewalla.com/", "firewalla.com"},
		{"port is ignored", "https://firewalla.com:8443/", "firewalla.com"},
		{"IDN", "https://www.bücher.de/", "xn--bcher-kva.de"},
		{"IDN uppercase", "https://WWW.BÜCHER.de/", "xn--bcher-kva.de"},
		{"punycode", "https://www.xn--bcher-kva.de/", "xn--bcher-kva.de"},
		{"fullwidth letters", "https://ｗｗｗ.firewalla.com/", "firewalla.com"},
		{"multi-label suffix", "https://www.bbc.co.uk/news", "bbc.co.uk"},
		{"private suffix", "https://Foo.Myshopify.com/", "foo.myshopify.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SiteOf(tt.url)
			if err != nil {
				t.Fatalf("SiteOf(%q) error: %v", tt.url, err)
			}
			if got.Domain != tt.want {
				t.Errorf("SiteOf(%q) = %q, want %q", tt.url, got.Domain, tt.want)
			}
		})
	}
}

func TestSiteOfErrors(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"IPv4", "http://192.168.1.1/"},
		{"IPv4 with trailing dot", "http://127.0.0.1./"},
		{"short IPv4", "http://127.1/"},
		{"decimal IPv4", "http://2130706433/"},
		{"hex IPv4", "http://0x7f.0.0.1/"},
		{"fullwidth IPv4", "http://１２７.０.０.１/"},
		{"IPv6", "https://[::1]/"},
		{"IPv4-mapped IPv6", "http://[::ffff:127.0.0.1]/"},
		{"ftp", "ftp://x.com"},
		{"javascript", "javascript:alert(1)"},
		{"file", "file:///etc/passwd"},
		{"view-source", "view-source:https://firewalla.com/"},
		{"no scheme", "firewalla.com"},
		{"empty", ""},
		{"empty host", "https:///path"},
		{"host maps to nothing", "https://\u00ad/"},
		{"unparsable", "https://firewalla.com/%zz"},
		{"invalid IDNA label", "https://a_b.com/"},
		{"two trailing dots", "https://firewalla.com../"},
		{"public suffix", "https://co.uk/"},
		{"private public suffix", "https://myshopify.com/"},
		{"TLD", "https://com/"},
		{"single label", "http://localhost/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SiteOf(tt.url)
			if err == nil {
				t.Errorf("SiteOf(%q) = %q, want an error", tt.url, got.Domain)
			}
		})
	}
}

func TestAllows(t *testing.T) {
	site := Site{Domain: "firewalla.com"}
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{"the domain", "https://firewalla.com/", true},
		{"http", "http://firewalla.com/x", true},
		{"www", "https://www.firewalla.com/products", true},
		{"deeper subdomain", "https://a.b.firewalla.com/", true},
		{"case and trailing dot", "HTTPS://WWW.Firewalla.COM./x", true},
		{"fullwidth letters", "https://ｗｗｗ.firewalla.com/", true},
		{"port", "https://firewalla.com:8443/", true},
		{"no scheme", "firewalla.com/products", true},
		{"no scheme, subdomain", "www.firewalla.com", true},
		{"userinfo before the host", "https://evil.com@firewalla.com/", true},
		{"backslash ends the host", "https://firewalla.com\\.evil.com/", true},

		{"suffix of another domain", "https://firewalla.com.evil.com/", false},
		{"prefixed name", "https://evilfirewalla.com/", false},
		{"backslash before @", "evil.com\\@firewalla.com", false},
		{"backslash before @ with scheme", "https://evil.com\\@firewalla.com", false},
		{"domain as userinfo", "https://firewalla.com@evil.com/", false},
		{"domain in query", "https://evil.com?@firewalla.com", false},
		{"view-source", "view-source:https://firewalla.com/", false},
		{"data", "data:text/html,<a href=https://firewalla.com>x</a>", false},
		{"javascript", "javascript:alert(1)", false},
		{"ftp", "ftp://firewalla.com/", false},
		// The browser driver allows about:blank itself; it is not on any site.
		{"about:blank", "about:blank", false},
		{"IPv4", "https://1.2.3.4/", false},
		{"IPv6", "https://[::1]/", false},
		{"empty", "", false},
		{"empty host", "https:///firewalla.com", false},
		{"two trailing dots", "https://firewalla.com../", false},
		{"host:port without scheme reads as a scheme", "firewalla.com:443/", false},
		{"unparsable", "https://firewalla.com/%zz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := site.Allows(tt.url); got != tt.want {
				t.Errorf("Allows(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

func TestAllowsIDNSite(t *testing.T) {
	site, err := SiteOf("https://bücher.de/")
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"https://WWW.BÜCHER.de./x", "https://www.xn--bcher-kva.de/"} {
		if !site.Allows(url) {
			t.Errorf("Allows(%q) = false, want true", url)
		}
	}
}
