// Adapted from cmd/tailcat/connlog.go in github.com/tailscale/tailcat v0.8.0,
// which is a main package and cannot be imported.
//
// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// maxLoggedRefusals bounds the refused keys remembered. Refused clients are
// unauthenticated, so the set could otherwise grow without limit. Past the cap,
// further refused keys are not logged.
const maxLoggedRefusals = 1024

// peerSource is the part of tailcat.Server that names a connection's client.
type peerSource interface {
	PeerKey(remote net.Addr) (key.NodePublic, bool)
	Status() *ipnstate.Status
}

// accessLog writes the same lines as "tailcat serve --log": one per client
// allowed or refused, and one when each connection opens and closes. It is
// separate from verbose logging and never logs the tailcat address.
type accessLog struct {
	logf  logger.Logf
	peers peerSource

	mu      sync.Mutex
	refused map[key.NodePublic]bool
}

// attachAccessLog wraps the hooks already set on srv. Call it just before
// srv.Start.
func attachAccessLog(srv *tailcat.Server) {
	l := &accessLog{logf: log.Printf, peers: srv}
	srv.AllowClient = l.wrapAllow(srv.AllowClient)
	if next := srv.OnTCP; next != nil {
		srv.OnTCP = func(port uint16) func(net.Conn) {
			h := next(port)
			dst := fmt.Sprintf("port=%d", port)
			if h != nil {
				dst += " service=forward"
			}
			return l.wrapTCP(dst, h)
		}
	}
	if next := srv.OnTCPForward; next != nil {
		srv.OnTCPForward = func(dst netip.AddrPort) func(net.Conn) {
			return l.wrapTCP("forward="+dst.String(), next(dst))
		}
	}
	if next := srv.OnUDPForward; next != nil {
		srv.OnUDPForward = func(dst netip.AddrPort) func(tailcat.ConnPacketConn) {
			return l.wrapUDP("forward="+dst.String(), next(dst))
		}
	}
}

// wrapAllow logs each admission decision. A nil next allows every client, as
// it does in tailcat.Server.
func (l *accessLog) wrapAllow(next func(key.NodePublic) bool) func(key.NodePublic) bool {
	return func(k key.NodePublic) bool {
		if next == nil || next(k) {
			l.logf("[peer] allowed key=%v", k)
			return true
		}
		// A refused client retries about once a second, so log it once.
		if l.firstRefusal(k) {
			l.logf("[peer] refused key=%v reason=not-in-allow", k)
		}
		return false
	}
}

func (l *accessLog) firstRefusal(k key.NodePublic) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refused[k] || len(l.refused) >= maxLoggedRefusals {
		return false
	}
	if l.refused == nil {
		l.refused = map[key.NodePublic]bool{}
	}
	l.refused[k] = true
	return true
}

// wrapTCP logs a connection to dst around next. A nil next is a refused
// connection: it is logged and stays nil, so the client still gets a reset.
func (l *accessLog) wrapTCP(dst string, next func(net.Conn)) func(net.Conn) {
	dst = "proto=tcp " + dst
	if next == nil {
		l.logf("[conn] refused %s", dst)
		return nil
	}
	return func(c net.Conn) {
		defer l.open(dst, c.RemoteAddr())()
		next(c)
	}
}

// wrapUDP is wrapTCP for a UDP flow. A nil next is not logged: every dropped
// packet asks again, which could flood the log.
func (l *accessLog) wrapUDP(dst string, next func(tailcat.ConnPacketConn)) func(tailcat.ConnPacketConn) {
	if next == nil {
		return nil
	}
	dst = "proto=udp " + dst
	return func(c tailcat.ConnPacketConn) {
		defer l.open(dst, c.RemoteAddr())()
		next(c)
	}
}

// open logs the start of a connection and returns a func that logs its end.
func (l *accessLog) open(dst string, remote net.Addr) func() {
	peer, via := "unknown", "unknown"
	if k, ok := l.peers.PeerKey(remote); ok {
		peer, via = k.String(), l.path(k)
	}
	l.logf("[conn] open peer=%s %s via=%s", peer, dst, via)
	start := time.Now()
	return func() {
		l.logf("[conn] close peer=%s %s duration=%v", peer, dst, time.Since(start).Round(time.Millisecond))
	}
}

// path reports how the client is reached now: directly, or through a relay.
func (l *accessLog) path(k key.NodePublic) string {
	ps, ok := l.peers.Status().Peer[k]
	switch {
	case !ok:
		return "unknown"
	case ps.CurAddr != "":
		return "direct:" + ps.CurAddr
	case ps.Relay != "":
		return "derp:" + ps.Relay
	}
	return "unknown"
}
