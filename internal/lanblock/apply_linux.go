package lanblock

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"syscall"
	"unsafe"
)

// Apply adds the routes to the main table of this process's network namespace through
// rtnetlink (needs NET_ADMIN there), and for every guarded address a rule per protocol that
// refuses packets to it (ProtocolsGuarded). A route or rule that exists already is no error.
func Apply(routes []Route, guards []net.IP) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	seq := uint32(0)
	for _, r := range routes {
		seq++
		if err := request(fd, seq, routeMessage(r, seq)); err != nil && !errors.Is(err, syscall.EEXIST) {
			return fmt.Errorf("route %s: %w", r, err)
		}
	}
	for _, g := range guards {
		for _, proto := range ProtocolsGuarded {
			seq++
			if err := request(fd, seq, ruleMessage(g, proto, seq)); err != nil && !errors.Is(err, syscall.EEXIST) {
				return fmt.Errorf("rule prohibit to %s ipproto %d: %w", g, proto, err)
			}
		}
	}
	return nil
}

// Netlink values of fib rules (linux/fib_rules.h), which package syscall leaves out.
const (
	fraDst         = 1
	fraPriority    = 6
	fraIPProto     = 22
	frActProhibit  = 8
	sizeofRuleHdr  = 12
	rulePriority   = 100
	rtmNewRuleType = syscall.RTM_NEWRULE
)

// ruleMessage is the RTM_NEWRULE request that refuses packets of one IP protocol to an address,
// ahead of the main table (priority 100). The kernel's own lookups name no protocol and pass.
func ruleMessage(dst net.IP, proto uint8, seq uint32) []byte {
	hdr := make([]byte, sizeofRuleHdr)
	hdr[0] = syscall.AF_INET
	hdr[1] = 32            // dst_len
	hdr[7] = frActProhibit // action
	prio := make([]byte, 4)
	binary.NativeEndian.PutUint32(prio, rulePriority)
	body := append(hdr, attr(fraDst, dst.To4())...)
	body = append(body, attr(fraPriority, prio)...)
	body = append(body, attr(fraIPProto, []byte{proto})...)
	msg := make([]byte, syscall.NLMSG_HDRLEN, syscall.NLMSG_HDRLEN+len(body))
	msg = append(msg, body...)
	binary.NativeEndian.PutUint32(msg[0:4], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:6], rtmNewRuleType)
	binary.NativeEndian.PutUint16(msg[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|syscall.NLM_F_CREATE|syscall.NLM_F_EXCL)
	binary.NativeEndian.PutUint32(msg[8:12], seq)
	return msg
}

func attr(typ uint16, data []byte) []byte {
	l := syscall.SizeofRtAttr + len(data)
	b := make([]byte, (l+3)&^3)
	binary.NativeEndian.PutUint16(b[0:2], uint16(l))
	binary.NativeEndian.PutUint16(b[2:4], typ)
	copy(b[4:], data)
	return b
}

// routeMessage is the RTM_NEWROUTE request of one route.
func routeMessage(r Route, seq uint32) []byte {
	rt := syscall.RtMsg{
		Family:   syscall.AF_INET,
		Dst_len:  uint8(prefix(r.Dst)),
		Table:    syscall.RT_TABLE_MAIN,
		Protocol: syscall.RTPROT_STATIC,
		Scope:    syscall.RT_SCOPE_UNIVERSE,
		Type:     syscall.RTN_UNICAST,
	}
	body := attr(syscall.RTA_DST, r.Dst.IP.To4())
	switch {
	case r.Prohibit:
		rt.Type = syscall.RTN_PROHIBIT
	case r.Gateway != nil:
		body = append(body, attr(syscall.RTA_GATEWAY, r.Gateway.To4())...)
		fallthrough
	default:
		if r.Gateway == nil {
			rt.Scope = syscall.RT_SCOPE_LINK
		}
		idx := make([]byte, 4)
		binary.NativeEndian.PutUint32(idx, uint32(r.Index))
		body = append(body, attr(syscall.RTA_OIF, idx)...)
	}
	rtb := (*[syscall.SizeofRtMsg]byte)(unsafe.Pointer(&rt))[:]
	msg := make([]byte, syscall.NLMSG_HDRLEN)
	msg = append(msg, rtb...)
	msg = append(msg, body...)
	binary.NativeEndian.PutUint32(msg[0:4], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:6], syscall.RTM_NEWROUTE)
	binary.NativeEndian.PutUint16(msg[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|syscall.NLM_F_CREATE|syscall.NLM_F_EXCL)
	binary.NativeEndian.PutUint32(msg[8:12], seq)
	return msg
}

// request sends one message and reads the kernel's acknowledgement.
func request(fd int, seq uint32, msg []byte) error {
	if err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 8192)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if m.Header.Seq != seq || m.Header.Type != syscall.NLMSG_ERROR {
				continue
			}
			if len(m.Data) < 4 {
				return errors.New("short netlink answer")
			}
			if code := int32(binary.NativeEndian.Uint32(m.Data[0:4])); code != 0 {
				return syscall.Errno(-code)
			}
			return nil
		}
	}
}
