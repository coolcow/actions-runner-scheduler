package lanblock

import (
	"net"
	"slices"
	"strings"
	"testing"
)

func cidr(s string) *net.IPNet {
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	n.IP = ip.To4()
	return n
}

func strs(routes []Route) []string {
	var out []string
	for _, r := range routes {
		out = append(out, r.String())
	}
	return out
}

func TestPlanRefusesTheLANAndTheOwnNetwork(t *testing.T) {
	ifaces := []Iface{{Index: 2, Addr: cidr("172.18.0.5/16")}, {Index: 1, Addr: cidr("127.0.0.1/8")}}
	routes, err := Plan(ifaces, net.ParseIP("172.18.0.1"), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := strs(routes)
	for _, want := range []string{"prohibit 10.0.0.0/8", "prohibit 172.16.0.0/12", "prohibit 192.168.0.0/16",
		"prohibit 169.254.0.0/16", "prohibit 100.64.0.0/10", "prohibit 172.18.0.0/17", "prohibit 172.18.128.0/17"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	for _, r := range got {
		if strings.HasPrefix(r, "prohibit 127.") || !strings.HasPrefix(r, "prohibit") && r != "172.18.0.1/32 dev #2" {
			t.Errorf("unexpected %q", r)
		}
	}
}

func TestPlanLetsTheCacheAndLANAllowThrough(t *testing.T) {
	ifaces := []Iface{{Index: 7, Addr: cidr("172.20.3.9/24")}}
	allow := []*net.IPNet{cidr("172.20.3.2/32"), cidr("192.168.1.5/32"), cidr("192.168.1.5/32"), cidr("10.0.0.0/8")}
	routes, err := Plan(ifaces, net.ParseIP("172.20.3.1"), 7, allow)
	if err != nil {
		t.Fatal(err)
	}
	got := strs(routes)
	for _, want := range []string{"172.20.3.2/32 dev #7", "192.168.1.5/32 via 172.20.3.1 dev #7", "prohibit 172.20.3.0/25",
		"prohibit 172.20.3.128/25", "prohibit 192.168.0.0/16", "10.0.0.0/8 via 172.20.3.1 dev #7"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	if slices.Contains(got, "prohibit 10.0.0.0/8") {
		t.Errorf("an allowed network that holds a whole blocked range is not refused: %v", got)
	}
	if n := len(slices.DeleteFunc(slices.Clone(got), func(s string) bool { return s != "192.168.1.5/32 via 172.20.3.1 dev #7" })); n != 1 {
		t.Errorf("the address given twice is one route, got %d", n)
	}
}

func TestPlanAllowedOwnNetworkStaysOpen(t *testing.T) {
	ifaces := []Iface{{Index: 3, Addr: cidr("172.20.3.9/24")}}
	routes, err := Plan(ifaces, net.ParseIP("172.20.3.1"), 3, []*net.IPNet{cidr("172.20.3.0/24")})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range strs(routes) {
		if strings.Contains(r, "172.20.3.") {
			t.Errorf("own network allowed, yet %q", r)
		}
	}
}

func TestPlanNeedsAGatewayForAllowedLAN(t *testing.T) {
	if _, err := Plan(nil, nil, 0, []*net.IPNet{cidr("192.168.1.5/32")}); err == nil {
		t.Fatal("no default route: an allowed LAN address cannot be reached")
	}
}

func TestProbes(t *testing.T) {
	ifaces := []Iface{{Index: 7, Addr: cidr("172.20.3.9/24")}}
	refused, open := Probes(ifaces, []*net.IPNet{cidr("192.168.1.5/32"), cidr("10.0.0.0/8")})
	has := func(list []net.IP, s string) bool {
		return slices.ContainsFunc(list, func(ip net.IP) bool { return ip.Equal(net.ParseIP(s)) })
	}
	for _, s := range []string{"192.168.0.1", "172.16.0.1", "169.254.0.1", "172.20.3.1"} {
		if !has(refused, s) {
			t.Errorf("%s should be probed as refused: %v", s, refused)
		}
	}
	if has(refused, "10.0.0.1") {
		t.Errorf("10.0.0.1 is allowed: %v", refused)
	}
	for _, s := range []string{"192.168.1.5", "1.1.1.1"} {
		if !has(open, s) {
			t.Errorf("%s should be probed as open: %v", s, open)
		}
	}
}

func TestPlanAllowedHalfOfOwnNetwork(t *testing.T) {
	ifaces := []Iface{{Index: 3, Addr: cidr("172.20.3.9/24")}}
	routes, err := Plan(ifaces, nil, 0, []*net.IPNet{cidr("172.20.3.0/25")})
	if err != nil {
		t.Fatal(err)
	}
	got := strs(routes)
	if slices.Contains(got, "prohibit 172.20.3.0/25") || !slices.Contains(got, "172.20.3.0/25 dev #3") || !slices.Contains(got, "prohibit 172.20.3.128/25") {
		t.Errorf("%v", got)
	}
}

func TestTheGatewayStaysANextHopButNoDestination(t *testing.T) {
	ifaces := []Iface{{Index: 2, Addr: cidr("172.18.0.5/16")}}
	routes, err := Plan(ifaces, net.ParseIP("172.18.0.1"), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel checks its own lookups of the gateway (ARP, reverse path) against the routes:
	// a refused gateway makes the default route fail now and then. So the gateway keeps a
	// route, and rules refuse it as a destination of real traffic.
	if got := strs(routes); !slices.Contains(got, "172.18.0.1/32 dev #2") {
		t.Errorf("no route to the gateway in %v", got)
	}
	g := Guards(ifaces, net.ParseIP("172.18.0.1"), nil)
	if len(g) != 1 || !g[0].Equal(net.ParseIP("172.18.0.1")) {
		t.Errorf("guards %v", g)
	}
	if g := Guards(ifaces, net.ParseIP("172.18.0.1"), []*net.IPNet{cidr("172.18.0.1/32")}); len(g) != 0 {
		t.Errorf("an allowed gateway needs no guard: %v", g)
	}
}

func TestIPv6LinkLocalCountsAsLeft(t *testing.T) {
	for _, c := range []struct {
		ip   string
		left bool
	}{
		{"fe80::42:acff:fe11:2", true},
		{"2001:db8::1", true},
		{"fd00::5", true},
		{"::1", false},
		{"172.17.0.2", false},
	} {
		if got := IPv6Left(net.ParseIP(c.ip)); got != c.left {
			t.Errorf("%s: %v, want %v", c.ip, got, c.left)
		}
	}
}
