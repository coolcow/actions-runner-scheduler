package config

import (
	"slices"
	"strings"
	"testing"
)

func TestHardeningPresetsAndSwitches(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		h    *Hardening
		want string
	}{
		{nil, "--security-opt no-new-privileges --cap-drop AUDIT_WRITE --cap-drop MKNOD --cap-drop NET_RAW"},
		{&Hardening{Preset: "off"}, ""},
		{&Hardening{Preset: "strict"}, "--security-opt no-new-privileges --cap-drop ALL"},
		{&Hardening{Sudo: &yes}, "--cap-drop AUDIT_WRITE --cap-drop MKNOD --cap-drop NET_RAW"},
		{&Hardening{Preset: "off", Sudo: &no}, "--security-opt no-new-privileges"},
		{&Hardening{KeepCapabilities: []string{"NET_RAW"}, DropCapabilities: []string{"SYS_CHROOT"}},
			"--security-opt no-new-privileges --cap-drop AUDIT_WRITE --cap-drop MKNOD --cap-drop SYS_CHROOT"},
		{&Hardening{Preset: "strict", KeepCapabilities: []string{"CHOWN"}}, "--security-opt no-new-privileges --cap-drop AUDIT_WRITE"},
	} {
		got := strings.Join(Runner{Hardening: c.h}.HardeningArgs(), " ")
		if c.h != nil && c.h.Preset == "strict" && len(c.h.KeepCapabilities) > 0 {
			// strict with CHOWN kept: every other default capability is dropped one by one.
			if !strings.HasPrefix(got, c.want) || strings.Contains(got, "CHOWN") || strings.Contains(got, "ALL") {
				t.Errorf("%+v: %s", c.h, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%+v: %q, want %q", c.h, got, c.want)
		}
	}
}

func TestHardeningIsChecked(t *testing.T) {
	for _, h := range []string{`{"preset":"loose"}`, `{"keepCapabilities":["SYS_ADMIN"]}`, `{"dropCapabilities":["cap_net_raw"]}`} {
		_, err := Parse([]byte(`{"name":"a","classes":[{"name":"c","repo":"https://github.com/o/r","labels":["x"],"weight":1,"runner":{"image":"i","command":["run"],"hardening":` + h + `}}]}`))
		if err == nil || !strings.Contains(err.Error(), "hardening") {
			t.Errorf("%s: %v", h, err)
		}
	}
	// Keeping a capability Docker does not grant by default would be host access by the back door.
	if slices.Contains(dockerDefaultCaps, "SYS_ADMIN") {
		t.Fatal("SYS_ADMIN is not a default capability")
	}
}
