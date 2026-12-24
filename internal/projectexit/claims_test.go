package projectexit

import "testing"

func TestPublicIPv4(t *testing.T) {
	for _, ip := range []string{"", "example.org", "::1", "::ffff:8.8.8.8", "2001:db8::1", "0.1.1.1", "127.0.0.1", "10.0.0.1", "169.254.1.1", "100.64.0.1", "192.168.1.1", "192.0.2.3", "198.18.0.254", "203.0.113.1", "224.0.0.5", "240.0.0.1", "255.255.255.255"} {
		if Public(ip) {
			t.Errorf("accepted %q", ip)
		}
	}
	if !Public("1.1.1.1") {
		t.Fatal("public v4 rejected")
	}
}
