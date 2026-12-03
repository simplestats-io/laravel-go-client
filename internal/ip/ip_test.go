package ip

import (
	"net/http"
	"testing"
	"time"
)

func header(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}

	return h
}

func TestAPublicPeerAddressIsUsedDirectly(t *testing.T) {
	if got := Resolve("198.51.100.75", header("X-Forwarded-For", "203.0.113.1")); got != "198.51.100.75" {
		t.Fatalf("got %q", got)
	}
}

func TestEachProxyHeaderIsResolvedBehindAPrivatePeer(t *testing.T) {
	for _, name := range proxyHeaders {
		if got := Resolve("10.0.0.1", header(name, "203.0.113.50")); got != "203.0.113.50" {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func TestCFConnectingIPWins(t *testing.T) {
	got := Resolve("10.0.0.1", header(
		"X-Forwarded-For", "203.0.113.1",
		"X-Real-IP", "203.0.113.2",
		"CF-Connecting-IP", "203.0.113.3",
	))
	if got != "203.0.113.3" {
		t.Fatalf("got %q", got)
	}
}

func TestTheFirstPublicAddressOfAChainWinsAndInvalidValuesAreSkipped(t *testing.T) {
	got := Resolve("10.0.0.1", header(
		"CF-Connecting-IP", "not-an-ip",
		"X-Forwarded-For", "192.168.1.1, 203.0.113.9, 203.0.113.10",
	))
	if got != "203.0.113.9" {
		t.Fatalf("got %q", got)
	}
}

func TestIPv6MappedAddressesAreNormalized(t *testing.T) {
	if got := Resolve("::ffff:203.0.113.5", http.Header{}); got != "203.0.113.5" {
		t.Errorf("got %q", got)
	}
	if got := Resolve("::ffff:172.17.0.1", header("X-Real-IP", "::ffff:203.0.113.6")); got != "203.0.113.6" {
		t.Errorf("got %q", got)
	}
}

func TestThePeerIsKeptWhenEveryHeaderIsPrivate(t *testing.T) {
	if got := Resolve("10.0.0.1", header("X-Forwarded-For", "192.168.0.1, 127.0.0.1")); got != "10.0.0.1" {
		t.Fatalf("got %q", got)
	}
}

func TestNAT64AddressesAreNotPublic(t *testing.T) {
	cases := map[string]bool{
		"64:ff9b::cb00:7101":   false,
		"64:ff9c::1":           true,
		"2001:4860:4860::8888": true,
		"fd00::1":              false,
		"fe80::1":              false,
		"::1":                  false,
		"8.8.8.8":              true,
		"172.16.0.1":           false,
		"169.254.1.1":          false,
		"240.0.0.1":            false,
	}

	for value, want := range cases {
		address, _ := Parse(value)
		if got := IsPublic(address); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", value, got, want)
		}
	}
}

func TestAddressesAndCIDRRangesAreBlocked(t *testing.T) {
	blocked := []string{"192.0.2.1", "10.0.0.0/8", "2001:db8::/32", "bogus/xx"}

	for address, want := range map[string]bool{
		"192.0.2.1":   true,
		"10.20.30.40": true,
		"2001:db8::1": true,
		"192.0.2.2":   false,
		"11.0.0.1":    false,
	} {
		if got := IsBlocked(address, blocked); got != want {
			t.Errorf("IsBlocked(%s) = %v, want %v", address, got, want)
		}
	}

	if !IsBlocked("1.2.3.4", []string{"0.0.0.0/0"}) {
		t.Error("0.0.0.0/0 blocks everything")
	}

	if !IsBlocked("2001:db8::1", []string{"2001:DB8:0:0::1"}) {
		t.Error("a listed IPv6 address matches in any spelling")
	}
}

func TestThePrivateIPWarningRepeatsAtMostOnceAnHour(t *testing.T) {
	var warning Warning
	start := time.Unix(1_000, 0)

	steps := []struct {
		after time.Duration
		want  bool
	}{
		{0, true},
		{time.Second, false},
		{3599 * time.Second, false},
		{3600 * time.Second, true},
		{3601 * time.Second, false},
	}

	for _, step := range steps {
		if got := warning.Claim(start.Add(step.after)); got != step.want {
			t.Errorf("after %s: got %v, want %v", step.after, got, step.want)
		}
	}
}
