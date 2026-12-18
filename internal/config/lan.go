package config

import (
	"fmt"
	"net"
	"slices"
	"strings"
)

// BlocksLAN says whether the runners of the class are kept out of the LAN
// ("lan": false in runner.hardening): they reach the internet, the node's own caches and the
// addresses of LANAllow, nothing else with a private address (docs/configuration.md#internet-only).
func (r Runner) BlocksLAN() bool {
	return r.Hardening != nil && r.Hardening.LANAccess != nil && !*r.Hardening.LANAccess
}

// LANAllowed are the networks of runner.hardening.lanAllow, an address standing for itself
// (/32). Only valid after validation.
func (r Runner) LANAllowed() []*net.IPNet {
	if r.Hardening == nil {
		return nil
	}
	var nets []*net.IPNet
	for _, a := range r.Hardening.LANAllow {
		if n, err := ParseLANAllow(a); err == nil {
			nets = append(nets, n)
		}
	}
	return nets
}

// ParseLANAllow reads one entry of lanAllow: an IPv4 address or network of at least /8.
func ParseLANAllow(s string) (*net.IPNet, error) {
	if ip := net.ParseIP(s); ip != nil {
		if ip.To4() == nil {
			return nil, fmt.Errorf("%q: IPv4 only", s)
		}
		return &net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)}, nil
	}
	ip, n, err := net.ParseCIDR(s)
	if err != nil || ip.To4() == nil {
		return nil, fmt.Errorf("%q: an IPv4 address or network, such as 192.168.1.5 or 192.168.1.0/24", s)
	}
	if ones, _ := n.Mask.Size(); ones < 8 {
		return nil, fmt.Errorf("%q: at most a /8", s)
	}
	return n, nil
}

// validateLAN checks lan and lanAllow, and refuses what would let a job undo the block: a
// Docker daemon with NET_ADMIN in the runner's network, extraArgs that choose the network or
// add capabilities, a runner that is a process on the node.
func (r Runner) validateLAN(at string) []error {
	h := r.Hardening
	if h == nil {
		return nil
	}
	var errs []error
	for _, a := range h.LANAllow {
		if _, err := ParseLANAllow(a); err != nil {
			errs = append(errs, fmt.Errorf("%s: runner.hardening.lanAllow: %w", at, err))
		}
	}
	if !r.BlocksLAN() {
		if len(h.LANAllow) > 0 {
			errs = append(errs, fmt.Errorf("%s: runner.hardening.lanAllow only goes with \"lan\": false", at))
		}
		return errs
	}
	if r.IsProcess() {
		errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false needs a container class, not runner.kind process", at))
	}
	if r.Docker != nil && r.Docker.Mode == DockerPrivileged {
		errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false does not go with runner.docker.mode privileged: its jobs could lift the block", at))
	}
	// A raw socket writes frames past the routes: NET_RAW must be dropped.
	if !slices.Contains(r.HardeningArgs(), "NET_RAW") && !slices.Contains(r.HardeningArgs(), "ALL") {
		errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false needs NET_RAW dropped (preset standard or strict, not keepCapabilities NET_RAW)", at))
	}
	for i, a := range r.ExtraArgs {
		flag, value, _ := strings.Cut(a, "=")
		if value == "" && i+1 < len(r.ExtraArgs) {
			value = r.ExtraArgs[i+1]
		}
		switch {
		case flag == "--privileged":
			errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false does not go with --privileged in extraArgs", at))
		case slices.Contains(networkFlags, flag) && r.Docker == nil:
			// The runner is in its holder's network (validateDocker says so for a daemon's).
			errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false: the runner shares its holder's network, so extraArgs cannot have %s", at, flag))
		case flag == "--cap-add":
			if c := strings.TrimPrefix(strings.ToUpper(value), "CAP_"); c == "ALL" || c == "NET_ADMIN" || c == "NET_RAW" || c == "SYS_ADMIN" {
				errs = append(errs, fmt.Errorf("%s: runner.hardening \"lan\": false does not go with --cap-add %s in extraArgs", at, value))
			}
		}
	}
	return errs
}

// lanSummary is the part of HardeningSummary about the LAN: empty unless the class is kept out.
func (r Runner) lanSummary() string {
	if !r.BlocksLAN() {
		return ""
	}
	if len(r.Hardening.LANAllow) == 0 {
		return ", no LAN"
	}
	return ", no LAN except " + strings.Join(r.Hardening.LANAllow, ", ")
}
