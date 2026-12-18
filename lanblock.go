package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/lanblock"
)

// holdNamespace keeps the network namespace of a runner without LAN (runtime.HolderArgs) until
// the container is stopped.
func holdNamespace() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
}

// runBlockLAN keeps this namespace out of the LAN (lanblock.Block) with the addresses, networks
// and names of allow still reachable; a name (the node's cache on its network) is resolved
// here, through Docker's DNS of that network.
func runBlockLAN(allow string) int {
	var nets []*net.IPNet
	for _, a := range strings.Split(allow, ",") {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		if n, err := config.ParseLANAllow(a); err == nil {
			nets = append(nets, n)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", a)
		cancel()
		if err != nil || len(ips) == 0 {
			fmt.Fprintf(os.Stderr, "arsch -block-lan: %s: %v\n", a, err)
			return 1
		}
		for _, ip := range ips {
			nets = append(nets, &net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)})
		}
	}
	routes, err := lanblock.Block(nets)
	for _, r := range routes {
		fmt.Println(r)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "arsch -block-lan:", err)
		return 1
	}
	return 0
}
