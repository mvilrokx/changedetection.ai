package policy

import (
	"net/netip"
	"testing"
)

func TestIsPublic(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", false},
		{"127.255.255.254", false},
		{"0.0.0.0", false},
		{"0.1.2.3", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"172.31.255.255", false},
		{"192.168.1.1", false},
		{"100.64.0.1", false},
		{"100.127.255.255", false},
		{"169.254.169.254", false},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"198.19.255.255", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"fe80::1", false},
		{"fe80::1%eth0", false},
		{"febf::1", false},
		{"fc00::1", false},
		{"fd12:3456::1", false},
		{"ff02::1", false},
		{"ff0e::1", false},
		{"64:ff9b::7f00:1", false},
		{"64:ff9b::808:808", false},
		{"2002:7f00:1::1", false},
		{"2001::1", false},
		{"2001:0:ffff::1", false},
		{"2001:db8::1", false},
		{"3fff::1", false},
		{"::ffff:10.0.0.1", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:0.0.0.0", false},
		{"100::1", false},
		{"4000::1", false},
		{"::7f00:1", false},
		{"64:ff9b:1::1", false},

		{"1.1.1.1", true},
		{"8.8.8.8", true},
		{"9.255.255.255", true},
		{"11.0.0.1", true},
		{"100.128.0.1", true},
		{"172.32.0.1", true},
		{"198.20.0.1", true},
		{"223.255.255.255", true},
		{"::ffff:1.1.1.1", true},
		{"2606:4700::1111", true},
		{"2001:4860:4860::8888", true},
		{"2a00:1450::1", true},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			if got := IsPublic(netip.MustParseAddr(tt.addr)); got != tt.want {
				t.Errorf("IsPublic(%s) = %v, want %v", tt.addr, got, tt.want)
			}
		})
	}
}

func TestIsPublicZeroAddr(t *testing.T) {
	if IsPublic(netip.Addr{}) {
		t.Error("IsPublic(zero Addr) = true, want false")
	}
}
