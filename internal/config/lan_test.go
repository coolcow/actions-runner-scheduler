package config

import (
	"strings"
	"testing"
)

func parseClassRunner(runner string) error {
	_, err := Parse([]byte(`{"name":"a","classes":[{"name":"c","repo":"https://github.com/o/r","labels":["x"],"weight":2,"memoryMB":2048,"runner":` + runner + `}]}`))
	return err
}

func TestLANBlockIsChecked(t *testing.T) {
	for _, c := range []struct{ runner, want string }{
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"lanAllow":["192.168.1.5","10.1.0.0/16"]}}`, ""},
		{`{"image":"i","command":["run"],"hardening":{"lanAllow":["192.168.1.5"]}}`, "only goes with"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"lanAllow":["fd00::1"]}}`, "IPv4"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"lanAllow":["nas.example"]}}`, "IPv4 address"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"lanAllow":["0.0.0.0/0"]}}`, "at most a /8"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--network","host"]}`, "--network"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--cap-add=NET_ADMIN"]}`, "--cap-add"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--cap-add","all"]}`, "--cap-add"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--privileged"]}`, "--privileged"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--add-host","mirror:192.168.1.5"]}`, "--add-host"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["-p","8080:80"]}`, "-p"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--cap-add","NET_RAW"]}`, "--cap-add"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"preset":"off"}}`, "NET_RAW"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"keepCapabilities":["NET_RAW"]}}`, "NET_RAW"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"preset":"strict"}}`, ""},
		{`{"image":"i","command":["run"],"hardening":{"lan":false,"sudo":true}}`, ""},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"docker":{"mode":"privileged","image":"docker:29-dind","cpus":1,"memoryMB":1024}}`, "privileged"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"docker":{"mode":"rootless","image":"docker:29-dind-rootless","cpus":1,"memoryMB":1024}}`, ""},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["/var/run/docker.sock:/var/run/docker.sock"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["/run:/host-run:ro"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["/:/host"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["/run/user/1000/docker.sock:/d.sock"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["/srv/agent/podman.sock:/p.sock"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["-v","/var/run/docker.sock:/var/run/docker.sock"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--volume=/var/run:/x"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--mount","type=bind,source=/run/docker.sock,target=/d"]}`, "Docker socket"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"extraArgs":["--volumes-from","other"]}`, "--volumes-from"},
		{`{"image":"i","command":["run"],"hardening":{"lan":false},"volumes":["pnpm-store:/pnpm","/srv/cache/ww:/cache"]}`, ""},
		{`{"image":"i","command":["run"],"volumes":["/var/run/docker.sock:/var/run/docker.sock"]}`, ""},
	} {
		err := parseClassRunner(c.runner)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.runner, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.runner, err, c.want)
		}
	}
}

func TestLANBlockSummary(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		h    *Hardening
		want string
	}{
		{nil, "standard"},
		{&Hardening{LANAccess: &yes}, "standard"},
		{&Hardening{LANAccess: &no}, "standard, no LAN"},
		{&Hardening{Sudo: &yes, LANAccess: &no, LANAllow: []string{"192.168.1.5"}}, "standard (sudo allowed), no LAN except 192.168.1.5"},
	} {
		r := Runner{Hardening: c.h}
		if got := r.HardeningSummary(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.h, got, c.want)
		}
		if r.BlocksLAN() != strings.Contains(c.want, "no LAN") {
			t.Errorf("%+v: BlocksLAN %v", c.h, r.BlocksLAN())
		}
	}
	if n := (Runner{Hardening: &Hardening{LANAccess: &no, LANAllow: []string{"192.168.1.5", "10.1.0.0/16"}}}).LANAllowed(); len(n) != 2 || n[0].String() != "192.168.1.5/32" || n[1].String() != "10.1.0.0/16" {
		t.Errorf("LANAllowed: %v", n)
	}
}
