package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Hardening limits what a runner container may do beyond its CPU, memory and process limits
// (docs/threat-model.md T1). A preset sets every switch; a switch that is set overrides it.
//
//   - standard (the default): no gain of privileges (setuid binaries such as sudo do not raise
//     a job's rights), and without the capabilities ordinary jobs never use (raw sockets,
//     device files, the audit log).
//   - strict: no capability at all, for code you do not trust; package installs, chown and
//     similar fail, so the runner image must bring what the jobs need.
//   - off: Docker's defaults, as before hardening existed.
type Hardening struct {
	Preset string `json:"preset,omitempty"`
	// Sudo, when set, overrides the preset: true lets setuid binaries such as sudo raise a
	// job's rights (no no-new-privileges), false forbids it.
	Sudo *bool `json:"sudo,omitempty"`
	// KeepCapabilities are capabilities the preset drops that this class keeps (NET_RAW for
	// ping, for example). It can only give back what Docker grants by default.
	KeepCapabilities []string `json:"keepCapabilities,omitempty"`
	// DropCapabilities are capabilities this class drops beyond the preset.
	DropCapabilities []string `json:"dropCapabilities,omitempty"`
	// LANAccess false ("lan": false) keeps the runners out of the LAN: the internet, the node's caches and LANAllow
	// stay reachable, no other private address (lan.go). No preset changes it; nil is true.
	LANAccess *bool `json:"lan,omitempty"`
	// LANAllow are IPv4 addresses or networks a class with LAN false may still reach.
	LANAllow []string `json:"lanAllow,omitempty"`
}

// The presets.
const (
	HardeningStandard = "standard"
	HardeningStrict   = "strict"
	HardeningOff      = "off"
)

// dockerDefaultCaps are the capabilities Docker grants a container by default.
var dockerDefaultCaps = []string{"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL",
	"MKNOD", "NET_BIND_SERVICE", "NET_RAW", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT"}

// standardDrops are the default capabilities ordinary jobs never use.
var standardDrops = []string{"AUDIT_WRITE", "MKNOD", "NET_RAW"}

var capName = regexp.MustCompile(`^[A-Z_]{2,32}$`)

func (h *Hardening) preset() string {
	if h == nil || h.Preset == "" {
		return HardeningStandard
	}
	return h.Preset
}

func (h *Hardening) validate(at string) []error {
	if h == nil {
		return nil
	}
	var errs []error
	if p := h.preset(); p != HardeningStandard && p != HardeningStrict && p != HardeningOff {
		errs = append(errs, fmt.Errorf("%s: runner.hardening.preset must be standard, strict or off", at))
	}
	for _, c := range h.KeepCapabilities {
		if !slices.Contains(dockerDefaultCaps, c) {
			errs = append(errs, fmt.Errorf("%s: runner.hardening.keepCapabilities: %q is not one of Docker's default capabilities (more needs extraArgs, which is host access)", at, c))
		}
	}
	for _, c := range h.DropCapabilities {
		if !capName.MatchString(c) {
			errs = append(errs, fmt.Errorf("%s: runner.hardening.dropCapabilities: %q is no capability name (upper case, without CAP_)", at, c))
		}
	}
	return errs
}

// HardeningArgs are the docker run flags of the class's hardening: the capabilities it drops
// and whether it forbids gaining privileges.
func (r Runner) HardeningArgs() []string {
	h := r.Hardening
	preset := h.preset()
	noNewPrivileges := preset != HardeningOff
	var drop []string
	switch preset {
	case HardeningStandard:
		drop = slices.Clone(standardDrops)
	case HardeningStrict:
		drop = slices.Clone(dockerDefaultCaps)
	}
	if h != nil {
		if h.Sudo != nil {
			noNewPrivileges = !*h.Sudo
		}
		drop = slices.DeleteFunc(drop, func(c string) bool { return slices.Contains(h.KeepCapabilities, c) })
		for _, c := range h.DropCapabilities {
			if !slices.Contains(drop, c) {
				drop = append(drop, c)
			}
		}
	}
	var args []string
	if noNewPrivileges {
		args = append(args, "--security-opt", "no-new-privileges")
	}
	if preset == HardeningStrict && len(drop) == len(dockerDefaultCaps) && (h == nil || len(h.KeepCapabilities) == 0) {
		return append(args, "--cap-drop", "ALL")
	}
	slices.Sort(drop)
	for _, c := range drop {
		args = append(args, "--cap-drop", c)
	}
	return args
}

// HardeningSummary says in a few words how the class is hardened, for the page and the API:
// the preset, every switch that departs from it, and whether the LAN is blocked.
func (r Runner) HardeningSummary() string {
	return r.presetSummary() + r.lanSummary()
}

// presetSummary is the preset and the switches that depart from it.
func (r Runner) presetSummary() string {
	h := r.Hardening
	s := h.preset()
	if h == nil {
		return s
	}
	var extra []string
	if h.Sudo != nil && *h.Sudo == (s != HardeningOff) {
		if *h.Sudo {
			extra = append(extra, "sudo allowed")
		} else {
			extra = append(extra, "no sudo")
		}
	}
	if len(h.KeepCapabilities) > 0 {
		extra = append(extra, "keeps "+strings.Join(h.KeepCapabilities, ", "))
	}
	if len(h.DropCapabilities) > 0 {
		extra = append(extra, "drops "+strings.Join(h.DropCapabilities, ", "))
	}
	if len(extra) > 0 {
		s += " (" + strings.Join(extra, "; ") + ")"
	}
	return s
}
