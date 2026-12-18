// Package lanblock keeps a runner out of the LAN ("lan": false in runner.hardening,
// docs/configuration.md#internet-only): routes in the network namespace the runner shares, which
// refuse every private address but the node's caches and the class's lanAllow. The helper that
// sets them runs once with NET_ADMIN in that namespace; the runner itself never has it.
package lanblock

import (
	"bytes"
	"fmt"
	"net"
	"slices"
)

// Blocked are the networks a runner without LAN does not reach: private (RFC 1918), shared
// (RFC 6598, also Tailscale), link-local (also cloud metadata), and the other special-purpose
// ranges no internet host has (also the documentation ranges).
var Blocked = mustNets("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4")

func mustNets(cidrs ...string) []*net.IPNet {
	var nets []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		nets = append(nets, n)
	}
	return nets
}

// Iface is one IPv4 address of the namespace with its network: Docker gives the container one per
// network it is on, and the kernel a route to that network, which reaches every container on it
// and the node itself (the network's gateway).
type Iface struct {
	Index int
	Addr  *net.IPNet
}

// Route is one route to add. Prohibit refuses the destination at once (EACCES); otherwise the
// destination goes out of the interface Index, through Gateway when it is set.
type Route struct {
	Dst      *net.IPNet
	Prohibit bool
	Gateway  net.IP
	Index    int
}

func (r Route) String() string {
	switch {
	case r.Prohibit:
		return "prohibit " + r.Dst.String()
	case r.Gateway != nil:
		return fmt.Sprintf("%s via %s dev #%d", r.Dst, r.Gateway, r.Index)
	default:
		return fmt.Sprintf("%s dev #%d", r.Dst, r.Index)
	}
}

func prefix(n *net.IPNet) int { ones, _ := n.Mask.Size(); return ones }

// covers says whether a holds all of b.
func covers(a, b *net.IPNet) bool { return prefix(a) <= prefix(b) && a.Contains(b.IP) }

// halves splits a network in its two halves, each one bit longer.
func halves(n *net.IPNet) []*net.IPNet {
	p := prefix(n) + 1
	mask := net.CIDRMask(p, 32)
	lo := n.IP.To4().Mask(mask)
	hi := slices.Clone(lo)
	hi[(p-1)/8] |= 0x80 >> ((p - 1) % 8)
	return []*net.IPNet{{IP: lo, Mask: mask}, {IP: hi, Mask: mask}}
}

// Plan computes the routes that keep a namespace out of the LAN. The kernel picks the longest
// matching prefix, so:
//
//   - every blocked range is refused, unless an allowed network holds all of it;
//   - the networks of the namespace's own interfaces are refused in two halves, each more specific
//     than the kernel's own route there, so neither other containers nor the node are reached;
//   - every allowed network gets a route more specific than what refuses it: on its interface
//     when it lies in that interface's network (the scheduler on the cache's network), otherwise
//     through the default gateway.
//
// The default route stays. Its gateway, the node, is the one address of the own networks that
// keeps a route: the kernel looks it up for its own needs (answering the gateway's ARP, the reverse
// path of what it sends), and a refused gateway made the internet fail now and then. Rules
// refuse it as the destination of the job's traffic instead (Guards, ProtocolsGuarded).
func Plan(ifaces []Iface, gateway net.IP, gatewayIndex int, allow []*net.IPNet) ([]Route, error) {
	var routes []Route
	coveredByAllow := func(n *net.IPNet) bool {
		return slices.ContainsFunc(allow, func(a *net.IPNet) bool { return covers(a, n) })
	}
	for _, b := range Blocked {
		if !coveredByAllow(b) {
			routes = append(routes, Route{Dst: b, Prohibit: true})
		}
	}
	var own []Iface
	for _, i := range ifaces {
		ip := i.Addr.IP.To4()
		if ip == nil || ip.IsLoopback() || prefix(i.Addr) >= 31 {
			continue
		}
		subnet := &net.IPNet{IP: ip.Mask(i.Addr.Mask), Mask: i.Addr.Mask}
		own = append(own, Iface{Index: i.Index, Addr: subnet})
		for _, h := range halves(subnet) {
			if !coveredByAllow(h) {
				routes = append(routes, Route{Dst: h, Prohibit: true})
			}
		}
	}
	// The gateways keep a route: rules refuse them as a destination (Guards).
	for _, g := range Guards(ifaces, gateway, allow) {
		at := slices.IndexFunc(own, func(i Iface) bool { return i.Addr.Contains(g) })
		routes = append(routes, Route{Dst: &net.IPNet{IP: g, Mask: net.CIDRMask(32, 32)}, Index: own[at].Index})
	}
	for _, a := range allow {
		a = &net.IPNet{IP: a.IP.To4().Mask(a.Mask), Mask: a.Mask}
		if a.IP == nil {
			return nil, fmt.Errorf("allowed %s: IPv4 only", a)
		}
		at := slices.IndexFunc(own, func(i Iface) bool { return covers(i.Addr, a) })
		switch {
		case at >= 0 && prefix(a) == prefix(own[at].Addr):
			// The kernel's own route to the network, which nothing refuses now.
		case at >= 0:
			routes = append(routes, Route{Dst: a, Index: own[at].Index})
		case gateway == nil:
			return nil, fmt.Errorf("allowed %s needs a default route, and there is none", a)
		default:
			routes = append(routes, Route{Dst: a, Gateway: gateway, Index: gatewayIndex})
		}
	}
	// Same destination twice (an allowed address given twice) would be refused by the kernel.
	slices.SortStableFunc(routes, func(x, y Route) int {
		if c := bytes.Compare(x.Dst.IP, y.Dst.IP); c != 0 {
			return c
		}
		return prefix(x.Dst) - prefix(y.Dst)
	})
	return slices.CompactFunc(routes, func(x, y Route) bool { return x.Dst.String() == y.Dst.String() }), nil
}

// ProtocolsGuarded are the IP protocols whose packets to a guarded gateway the rules refuse:
// everything a job can send without raw sockets (NET_RAW is dropped for these classes).
var ProtocolsGuarded = []uint8{1 /* ICMP (ping sockets) */, 6 /* TCP */, 17 /* UDP */, 33 /* DCCP */, 132 /* SCTP */, 136 /* UDP-Lite */}

// Guards are the gateways of the namespace's own networks that are not allowed: the default
// gateway, and the first address of every other own network, where Docker puts the node.
func Guards(ifaces []Iface, gateway net.IP, allow []*net.IPNet) []net.IP {
	var out []net.IP
	for _, i := range ifaces {
		ip := i.Addr.IP.To4()
		if ip == nil || ip.IsLoopback() || prefix(i.Addr) >= 31 {
			continue
		}
		subnet := &net.IPNet{IP: ip.Mask(i.Addr.Mask), Mask: i.Addr.Mask}
		g := slices.Clone(subnet.IP)
		g[3]++
		if gw := gateway.To4(); gw != nil && subnet.Contains(gw) {
			g = gw
		}
		if g.Equal(ip) || slices.ContainsFunc(allow, func(a *net.IPNet) bool { return a.Contains(g) }) ||
			slices.ContainsFunc(out, g.Equal) {
			continue
		}
		out = append(out, g)
	}
	return out
}

// Probes are the addresses that tell whether the routes hold: each blocked range, each own
// network and its gateway must be refused; each allowed network and the internet must not.
func Probes(ifaces []Iface, allow []*net.IPNet) (refused, open []net.IP) {
	first := func(n *net.IPNet) net.IP {
		ip := slices.Clone(n.IP.To4().Mask(n.Mask))
		ip[3]++
		return ip
	}
	isAllowed := func(ip net.IP) bool {
		return slices.ContainsFunc(allow, func(a *net.IPNet) bool { return a.Contains(ip) })
	}
	for _, b := range Blocked {
		if p := first(b); !isAllowed(p) {
			refused = append(refused, p)
		}
	}
	for _, i := range ifaces {
		ip := i.Addr.IP.To4()
		if ip == nil || ip.IsLoopback() || prefix(i.Addr) >= 31 {
			continue
		}
		// The gateway (the node) is the network's first address in Docker's networks.
		if p := first(i.Addr); !isAllowed(p) && !p.Equal(ip) {
			refused = append(refused, p)
		}
	}
	for _, a := range allow {
		open = append(open, a.IP.To4())
	}
	// An internet address: the default route must still be there.
	return refused, append(open, net.IPv4(1, 1, 1, 1).To4())
}
