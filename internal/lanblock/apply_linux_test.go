package lanblock

import (
	"errors"
	"net"
	"runtime"
	"syscall"
	"testing"
)

// TestApplyInANewNamespace adds routes in a network namespace of its own (needs root, as in a
// container of CI or a developer's machine with sudo; skipped otherwise).
func TestApplyInANewNamespace(t *testing.T) {
	done := make(chan error)
	go func() {
		// The thread stays in the new namespace and is thrown away when this goroutine ends.
		runtime.LockOSThread()
		if err := syscall.Unshare(syscall.CLONE_NEWNET); err != nil {
			done <- errSkip{err}
			return
		}
		routes := []Route{{Dst: cidr("192.168.0.0/16"), Prohibit: true}, {Dst: cidr("10.0.0.0/8"), Prohibit: true}}
		guards := []net.IP{net.ParseIP("10.9.9.9").To4()}
		if err := Apply(routes, guards); err != nil {
			done <- err
			return
		}
		// Again: routes and rules that exist are no error.
		if err := Apply(routes, guards); err != nil {
			done <- err
			return
		}
		_, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("192.168.1.1"), Port: 9})
		if !errors.Is(err, syscall.EACCES) {
			done <- errors.New("192.168.1.1 not refused: " + errString(err))
			return
		}
		// 10.9.9.9 is refused by its rule before the routes; 10.0.0.0/8 is refused anyway, so
		// check the rule alone with an address no route refuses.
		if err := Apply(nil, []net.IP{net.ParseIP("203.0.113.9").To4()}); err != nil {
			done <- err
			return
		}
		if _, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 9}); !errors.Is(err, syscall.EACCES) {
			done <- errors.New("203.0.113.9 not refused by its rule: " + errString(err))
			return
		}
		done <- Verify([]net.IP{net.ParseIP("10.1.2.3"), net.ParseIP("192.168.5.5")}, nil)
	}()
	err := <-done
	var skip errSkip
	if errors.As(err, &skip) {
		t.Skip("no network namespace of its own:", skip.err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type errSkip struct{ err error }

func (e errSkip) Error() string { return e.err.Error() }

func errString(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}
