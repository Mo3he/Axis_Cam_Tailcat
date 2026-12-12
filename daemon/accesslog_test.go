package main

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

type fakePeers struct {
	key    key.NodePublic
	status ipnstate.PeerStatus
}

func (f *fakePeers) PeerKey(net.Addr) (key.NodePublic, bool) { return f.key, !f.key.IsZero() }

func (f *fakePeers) Status() *ipnstate.Status {
	return &ipnstate.Status{Peer: map[key.NodePublic]*ipnstate.PeerStatus{f.key: &f.status}}
}

func TestAccessLog(t *testing.T) {
	var lines []string
	peers := &fakePeers{}
	l := &accessLog{peers: peers, logf: func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	}}
	expect := func(want ...string) {
		t.Helper()
		if len(lines) != len(want) {
			t.Fatalf("logged %q, want %d lines", lines, len(want))
		}
		for i := range want {
			if !strings.HasPrefix(lines[i], want[i]) {
				t.Errorf("line %d = %q, want prefix %q", i, lines[i], want[i])
			}
		}
		lines = nil
	}

	good, bad := key.NewNode().Public(), key.NewNode().Public()
	if !l.wrapAllow(nil)(good) {
		t.Error("a nil hook must still allow every client")
	}
	expect("[peer] allowed key=" + good.String())

	allow := l.wrapAllow(func(k key.NodePublic) bool { return k == good })
	if !allow(good) || allow(bad) || allow(bad) {
		t.Error("logging changed an allow decision")
	}
	expect("[peer] allowed key="+good.String(),
		"[peer] refused key="+bad.String()+" reason=not-in-allow") // once, not per retry

	if l.wrapTCP("port=81", nil) != nil {
		t.Error("a refused connection must keep its nil handler")
	}
	expect("[conn] refused proto=tcp port=81")

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	serve := func(via string) {
		t.Helper()
		ran := false
		l.wrapTCP("port=80", func(c net.Conn) { ran = c == a })(a)
		if !ran {
			t.Error("handler did not get the original connection")
		}
		peer := "unknown"
		if !peers.key.IsZero() {
			peer = peers.key.String()
		}
		expect("[conn] open peer="+peer+" proto=tcp port=80 via="+via,
			"[conn] close peer="+peer+" proto=tcp port=80 duration=")
	}
	serve("unknown")
	peers.key = good
	peers.status.Relay = "fra"
	serve("derp:fra")
	peers.status.CurAddr = "192.0.2.1:41641"
	serve("direct:192.0.2.1:41641")
}
