package lanblock

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
)

// Interfaces lists the IPv4 addresses of this network namespace, and says whether any interface
// has an IPv6 address other than loopback (IPv6 is meant to be off: a link-local fe80:: address
// would reach the neighbours on the runner's network, which the routes do not cover).
func Interfaces() (ifaces []Iface, ipv6 bool, err error) {
	list, err := net.Interfaces()
	if err != nil {
		return nil, false, err
	}
	for _, i := range list {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, false, err
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if n.IP.To4() != nil {
				ifaces = append(ifaces, Iface{Index: i.Index, Addr: n})
			} else if IPv6Left(n.IP) {
				ipv6 = true
			}
		}
	}
	return ifaces, ipv6, nil
}

// IPv6Left says whether an IPv6 address of the namespace leaves the block open: any but loopback,
// link-local included.
func IPv6Left(ip net.IP) bool {
	return ip.To4() == nil && !ip.IsLoopback()
}

// DefaultGateway reads the IPv4 default route of this namespace from /proc/net/route.
func DefaultGateway() (net.IP, int, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	return parseRoutes(f)
}

func parseRoutes(r io.Reader) (net.IP, int, error) {
	s := bufio.NewScanner(r)
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(f[2])
		if err != nil || len(b) != 4 {
			continue
		}
		// The kernel writes the address in the machine's byte order; on every platform the node
		// runs on that is little-endian.
		gw := make(net.IP, 4)
		binary.BigEndian.PutUint32(gw, binary.LittleEndian.Uint32(b))
		i, err := net.InterfaceByName(f[0])
		if err != nil {
			return nil, 0, fmt.Errorf("default route on %s: %w", f[0], err)
		}
		return gw, i.Index, nil
	}
	return nil, 0, errors.New("no default route")
}

// Verify asks the kernel where a packet to each probe would go (a UDP connect sends nothing):
// every refused one must be refused, every open one must have a route.
func Verify(refused, open []net.IP) error {
	var errs []error
	try := func(ip net.IP) error {
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: 9})
		if err == nil {
			c.Close()
		}
		return err
	}
	for _, ip := range refused {
		if try(ip) == nil {
			errs = append(errs, fmt.Errorf("%s is still reachable", ip))
		}
	}
	for _, ip := range open {
		if err := try(ip); err != nil {
			errs = append(errs, fmt.Errorf("%s should be reachable: %w", ip, err))
		}
	}
	return errors.Join(errs...)
}

// Block keeps this network namespace out of the LAN but for allow, and checks the result.
func Block(allow []*net.IPNet) ([]Route, error) {
	ifaces, ipv6, err := Interfaces()
	if err != nil {
		return nil, err
	}
	if ipv6 {
		return nil, errors.New("the namespace has IPv6, which this block does not cover (run the container with net.ipv6.conf.all.disable_ipv6=1 and net.ipv6.conf.default.disable_ipv6=1)")
	}
	gw, idx, err := DefaultGateway()
	if err != nil {
		return nil, err
	}
	routes, err := Plan(ifaces, gw, idx, allow)
	if err != nil {
		return nil, err
	}
	if err := Apply(routes, Guards(ifaces, gw, allow)); err != nil {
		return nil, err
	}
	refused, open := Probes(ifaces, allow)
	return routes, Verify(refused, open)
}
