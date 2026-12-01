/*
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

package httpmw

import "net/netip"

// unroutableRanges are the special-purpose ranges that netip.Addr.IsGlobalUnicast and IsPrivate
// still accept, but that no client on the internet connects from: carrier-grade NAT (RFC 6598),
// protocol assignments, documentation, benchmarking, the deprecated 6to4 relay, the reserved class E
// block, and the IPv6 local-use translation, discard, benchmarking, documentation, and SRv6 prefixes.
var unroutableRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
}

// PublicAddress returns host as an address, with an IPv4 address mapped into IPv6 written as IPv4,
// and reports whether it is a public unicast address. Loopback, link-local, multicast, unspecified,
// private, unique local, shared, reserved, and documentation addresses are not public. Behind a
// proxy, an ingress, or a load balancer, the TCP peer is a private address that names no client.
func PublicAddress(host string) (string, bool) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || isUnroutable(addr) {
		return "", false
	}
	return addr.String(), true
}

// isUnroutable reports whether addr is in one of the ranges that no internet client uses.
func isUnroutable(addr netip.Addr) bool {
	for _, prefix := range unroutableRanges {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
