// Package ip resolves the visitor's IP address and checks it against the blocked addresses, as
// laravel-client's CheckTracking does.
package ip

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// proxyHeaders are checked in this order when the connection's address is not public (a proxy
// or load balancer in front of the app); the first public address wins. X-Forwarded-For only
// arrives here from a trusted proxy: the framework strips it from every other peer. The other
// three are read from any peer with a private address, as laravel-client does, so a client can
// set them whenever the proxy in front passes them through (see the README's security note).
var proxyHeaders = []string{"CF-Connecting-IP", "True-Client-IP", "X-Forwarded-For", "X-Real-IP"}

// Resolve returns the first public address of the peer and the proxy headers, else the peer's.
func Resolve(peer string, headers http.Header) string {
	address, ok := Parse(peer)
	if !ok {
		return peer
	}
	if IsPublic(address) {
		return address.String()
	}

	for _, name := range proxyHeaders {
		for _, value := range headers.Values(name) {
			for candidate := range strings.SplitSeq(value, ",") {
				if parsed, ok := Parse(strings.TrimSpace(candidate)); ok && IsPublic(parsed) {
					return parsed.String()
				}
			}
		}
	}

	return address.String()
}

// Parse reads an address with or without a port or zone, IPv4-mapped IPv6 as IPv4.
func Parse(candidate string) (netip.Addr, bool) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return netip.Addr{}, false
	}

	address, err := netip.ParseAddr(candidate)
	if err != nil {
		port, portErr := netip.ParseAddrPort(candidate)
		if portErr != nil {
			return netip.Addr{}, false
		}
		address = port.Addr()
	}

	return address.WithZone("").Unmap(), true
}

// IsPublic is PHP's FILTER_FLAG_NO_PRIV_RANGE | FILTER_FLAG_NO_RES_RANGE, which the other
// clients use. Documentation ranges (198.51.100.0/24, ...) count as public there, so they do
// here.
func IsPublic(address netip.Addr) bool {
	address = address.Unmap()

	if address.Is4() {
		octets := address.As4()
		first, second := octets[0], octets[1]

		return !(first == 10 ||
			(first == 172 && second >= 16 && second <= 31) ||
			(first == 192 && second == 168) ||
			first == 0 ||
			first == 127 ||
			(first == 169 && second == 254) ||
			first >= 240)
	}

	bytes := address.As16()

	return !(address.IsUnspecified() ||
		address.IsLoopback() ||
		bytes[0]&0xfe == 0xfc ||
		(bytes[0] == 0xfe && bytes[1]&0xc0 == 0x80) ||
		// NAT64 (64:ff9b::/96), reserved in PHP's filter as well.
		netip.MustParsePrefix("64:ff9b::/96").Contains(address))
}

// IsBlocked reports whether address equals a listed address or lies in a listed CIDR range
// (IPv4 and IPv6).
func IsBlocked(address string, blocked []string) bool {
	parsed, parsedOK := Parse(address)

	for _, entry := range blocked {
		entry = strings.TrimSpace(entry)

		subnet, bits, isRange := strings.Cut(entry, "/")
		if !isRange {
			// Parsed, so 2001:DB8::1 matches 2001:db8::1 and ::ffff:1.2.3.4 matches 1.2.3.4.
			listed, ok := Parse(entry)
			if entry == address || (ok && parsedOK && listed == parsed) {
				return true
			}

			continue
		}

		if !parsedOK {
			continue
		}

		base, ok := Parse(subnet)
		size, err := strconv.Atoi(bits)
		if !ok || err != nil || size < 0 || base.Is4() != parsed.Is4() || size > base.BitLen() {
			continue
		}

		prefix, err := base.Prefix(size)
		if err == nil && prefix.Contains(parsed) {
			return true
		}
	}

	return false
}

// WarningInterval is how often the untrusted proxy warning may repeat.
const WarningInterval = time.Hour

// Warning remembers when the untrusted proxy warning was last logged.
type Warning struct {
	last atomic.Int64
}

// Claim reports whether the warning may be logged at now, and if so records it. The warning is
// logged at most once per WarningInterval.
func (w *Warning) Claim(now time.Time) bool {
	previous := w.last.Load()
	if previous != 0 && now.Unix()-previous < int64(WarningInterval/time.Second) {
		return false
	}

	return w.last.CompareAndSwap(previous, now.Unix())
}
