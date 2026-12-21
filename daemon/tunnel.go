package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/wgengine/filter"
)

// dialTimeout bounds the connect to the camera's own service. Loopback, so a
// slow answer means the service is down rather than far away.
const dialTimeout = 5 * time.Second

// ClientInfo describes one connected client for the UI. Built from live
// connections because tailcat's Server.Status never reports peers.
type ClientInfo struct {
	Address   string `json:"address"`
	Active    int    `json:"active"`
	Total     int    `json:"total"`
	FirstSeen string `json:"firstSeen"`
	LastSeen  string `json:"lastSeen"`
}

// clientTracker records live tunnel connections per client address.
type clientTracker struct {
	mu      sync.Mutex
	clients map[string]*clientEntry
	lastAct time.Time
}

type clientEntry struct {
	active    int
	total     int
	firstSeen time.Time
	lastSeen  time.Time
}

func newClientTracker() *clientTracker {
	return &clientTracker{clients: map[string]*clientEntry{}, lastAct: time.Now()}
}

func (t *clientTracker) open(remote net.Addr) string {
	key := clientKeyOf(remote)
	now := time.Now()

	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.clients[key]
	if e == nil {
		e = &clientEntry{firstSeen: now}
		t.clients[key] = e
	}
	e.active++
	e.total++
	e.lastSeen = now
	t.lastAct = now
	return key
}

func (t *clientTracker) close(key string) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.clients[key]; e != nil {
		if e.active > 0 {
			e.active--
		}
		e.lastSeen = now
	}
	t.lastAct = now
}

func (t *clientTracker) snapshot() []ClientInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]ClientInfo, 0, len(t.clients))
	for addr, e := range t.clients {
		out = append(out, ClientInfo{
			Address:   addr,
			Active:    e.active,
			Total:     e.total,
			FirstSeen: e.firstSeen.UTC().Format(time.RFC3339),
			LastSeen:  e.lastSeen.UTC().Format(time.RFC3339),
		})
	}
	slices.SortFunc(out, func(a, b ClientInfo) int { return strings.Compare(a.Address, b.Address) })
	return out
}

// idleSince returns when connection activity last ended, or now if any is open.
func (t *clientTracker) idleSince() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.anyActiveLocked() {
		return time.Now()
	}
	return t.lastAct
}

func (t *clientTracker) anyActiveLocked() bool {
	for _, e := range t.clients {
		if e.active > 0 {
			return true
		}
	}
	return false
}

func clientKeyOf(remote net.Addr) string {
	if remote == nil {
		return "unknown"
	}
	if ap, err := netip.ParseAddrPort(remote.String()); err == nil {
		return ap.Addr().String()
	}
	return remote.String()
}

// PortInfo reports whether the camera is actually listening on a forwarded
// port. Port 22 is commonly closed because AXIS OS ships SSH disabled.
type PortInfo struct {
	Port      int  `json:"port"`
	Listening bool `json:"listening"`

	// Target is set for a mapping: a camera port, or host:port if LAN is set.
	// LAN hosts are not probed, so Listening is always false for them.
	Target string `json:"target,omitempty"`
	LAN    bool   `json:"lan,omitempty"`
}

func portInfo(f forward) PortInfo {
	info := PortInfo{Port: int(f.port), LAN: f.host != ""}
	if f.mapped {
		info.Target = f.target()
	}
	if !info.LAN {
		info.Listening = portListening(int(f.targetPort))
	}
	return info
}

// Status is the tunnel state reported to the web UI. Address is included
// because the UI is the intended way to read it; it is never logged.
type Status struct {
	Running     bool         `json:"running"`
	Address     string       `json:"address,omitempty"`
	Pinned      bool         `json:"pinned"`
	StartedAt   string       `json:"startedAt,omitempty"`
	StopsAt     string       `json:"stopsAt,omitempty"`
	Clients     []ClientInfo `json:"clients"`
	Ports       []PortInfo   `json:"ports"`
	ExitNode    string       `json:"exitNode"`
	LastError   string       `json:"lastError,omitempty"`
	TailcatVers string       `json:"tailcatVersion"`
}

// Manager owns the tailcat server lifecycle.
type Manager struct {
	store   *Store
	keyPath string
	clients *clientTracker

	mu        sync.Mutex
	srv       *tailcat.Server
	addr      string
	startedAt time.Time
	stopsAt   time.Time
	pinned    bool
	lastErr   string
	stopTimer *time.Timer
}

func NewManager(store *Store, stateDir string) *Manager {
	return &Manager{
		store:   store,
		keyPath: filepath.Join(stateDir, "key.json"),
		clients: newClientTracker(),
	}
}

// Start brings the tunnel up; it is a no-op if already running.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv != nil {
		return nil
	}

	cfg := m.store.Get()

	logf := logger.Discard
	if cfg.Verbose {
		// Never logs the address: that string is the tunnel credential and
		// would otherwise reach syslog and any server report.
		logf = func(format string, args ...any) { log.Printf(format, args...) }
	}

	priv, pinned, err := m.loadKey(cfg.PinAddress)
	if err != nil {
		m.lastErr = err.Error()
		return err
	}

	srv := &tailcat.Server{
		Key:          priv.Private,
		PresharedKey: priv.Public.PresharedKey,
		Logf:         logf,
		DERPMapURL:   cfg.DERPMapURL,
		Hybrid:       cfg.Hybrid,
	}
	if cfg.RegionID > 0 {
		srv.RegionID = tailcfg.DERPRegionID(cfg.RegionID)
	}

	forwards, err := parseForwards(cfg.Ports)
	if err != nil {
		m.lastErr = err.Error()
		return err
	}
	served := make(map[uint16]forward, len(forwards))
	for _, f := range forwards {
		served[f.port] = f
		srv.ServedTCPPorts = append(srv.ServedTCPPorts,
			filter.PortRange{First: f.port, Last: f.port})
	}
	srv.OnTCP = func(port uint16) func(net.Conn) {
		f, ok := served[port]
		if !ok {
			return nil
		}
		return func(c net.Conn) {
			key := m.clients.open(c.RemoteAddr())
			defer m.clients.close(key)
			if f.host != "" {
				proxyTCP(c, f.target(), logf)
				return
			}
			proxyCamera(c, f.targetPort, logf)
		}
	}

	if cfg.ExitNodeMode != ExitNodeOff {
		prefixes, err := parsePrefixes(cfg.ExitNodeAllow)
		if err != nil {
			m.lastErr = err.Error()
			return err
		}
		restricted := cfg.ExitNodeMode == ExitNodeRestricted
		permit := func(dst netip.AddrPort) bool {
			if !restricted {
				return true
			}
			for _, p := range prefixes {
				if p.Contains(dst.Addr()) {
					return true
				}
			}
			return false
		}
		srv.AllowProxy = permit
		srv.OnTCPForward = func(dst netip.AddrPort) func(net.Conn) {
			if !permit(dst) {
				return nil
			}
			return func(c net.Conn) {
				key := m.clients.open(c.RemoteAddr())
				defer m.clients.close(key)
				proxyTCP(c, dst.String(), logf)
			}
		}
		srv.OnUDPForward = func(dst netip.AddrPort) func(tailcat.ConnPacketConn) {
			if !permit(dst) {
				return nil
			}
			return func(c tailcat.ConnPacketConn) {
				key := m.clients.open(c.RemoteAddr())
				defer m.clients.close(key)
				up, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
				if err != nil {
					c.Close()
					return
				}
				tailcat.ProxyPacketConns(c, up)
			}
		}
	}

	var allowedClients tailcat.KeySet
	for _, raw := range cfg.AllowedClients {
		var k key.NodePublic
		if err := k.UnmarshalText([]byte(raw)); err != nil {
			m.lastErr = fmt.Sprintf("invalid client key %q", raw)
			return fmt.Errorf("invalid client key %q: %w", raw, err)
		}
		allowedClients.Add(k)
	}
	if len(cfg.AllowedClients) > 0 {
		srv.AllowClient = allowedClients.Contains
	}

	if cfg.AccessLog {
		attachAccessLog(srv)
	}

	if err := srv.Start(); err != nil {
		srv.Close()
		m.lastErr = err.Error()
		return fmt.Errorf("start tunnel: %w", err)
	}

	m.srv = srv
	m.addr = string(srv.TailcatAddr())
	m.startedAt = time.Now()
	m.clients = newClientTracker()
	m.pinned = pinned
	m.lastErr = ""
	m.armAutoStopLocked(cfg)
	return nil
}

// Stop tears the tunnel down. With an ephemeral key the address is dead
// permanently once this returns.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	if m.stopTimer != nil {
		m.stopTimer.Stop()
		m.stopTimer = nil
	}
	if m.srv == nil {
		return
	}
	m.srv.Close()
	m.srv = nil
	m.addr = ""
	m.stopsAt = time.Time{}
}

// Restart applies configuration changes to a running tunnel.
func (m *Manager) Restart() error {
	m.Stop()
	return m.Start()
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	cfg := m.store.Get()
	st := Status{
		Running:     m.srv != nil,
		Pinned:      m.pinned,
		ExitNode:    cfg.ExitNodeMode,
		LastError:   m.lastErr,
		TailcatVers: tailcatVersion,
		Clients:     []ClientInfo{},
		Ports:       []PortInfo{},
	}
	forwards, _ := parseForwards(cfg.Ports) // the store only holds valid entries
	for _, f := range forwards {
		st.Ports = append(st.Ports, portInfo(f))
	}
	if m.srv == nil {
		return st
	}

	st.Address = m.addr
	st.StartedAt = m.startedAt.UTC().Format(time.RFC3339)
	if !m.stopsAt.IsZero() {
		st.StopsAt = m.stopsAt.UTC().Format(time.RFC3339)
	}
	st.Clients = m.clients.snapshot()
	return st
}

// armAutoStopLocked schedules the auto-stop timer. m.mu must be held.
func (m *Manager) armAutoStopLocked(cfg Config) {
	if m.stopTimer != nil {
		m.stopTimer.Stop()
		m.stopTimer = nil
	}
	if cfg.AutoStopMode == AutoStopOff {
		m.stopsAt = time.Time{}
		return
	}

	d := time.Duration(cfg.AutoStopMinutes) * time.Minute
	m.stopsAt = time.Now().Add(d)
	m.stopTimer = time.AfterFunc(d, func() { m.onAutoStop(cfg) })
}

func (m *Manager) onAutoStop(cfg Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv == nil {
		return
	}
	if cfg.AutoStopMode == AutoStopIdle {
		idle := time.Since(m.clients.idleSince())
		want := time.Duration(cfg.AutoStopMinutes) * time.Minute
		if idle < want {
			// Activity since the timer was armed: wait out the remainder.
			remaining := want - idle
			m.stopsAt = time.Now().Add(remaining)
			m.stopTimer = time.AfterFunc(remaining, func() { m.onAutoStop(cfg) })
			return
		}
	}
	log.Printf("auto-stop (%s) reached, closing tunnel", cfg.AutoStopMode)
	m.stopLocked()
}

// loadKey returns the key to serve with. A pinned key is kept 0600 in
// localdata, never in the parameter store: key plus address is full access.
func (m *Manager) loadKey(pin bool) (*tailcat.PrivateKey, bool, error) {
	if !pin {
		return tailcat.NewPrivateKey(), false, nil
	}

	data, err := os.ReadFile(m.keyPath)
	switch {
	case err == nil:
		pk := &tailcat.PrivateKey{}
		if err := json.Unmarshal(data, pk); err != nil {
			return nil, false, fmt.Errorf("stored key is unreadable: %w", err)
		}
		return pk, true, nil
	case errors.Is(err, os.ErrNotExist):
		pk := tailcat.NewPrivateKey()
		out, err := json.Marshal(pk)
		if err != nil {
			return nil, false, err
		}
		if err := os.WriteFile(m.keyPath, out, 0o600); err != nil {
			return nil, false, fmt.Errorf("save key: %w", err)
		}
		return pk, true, nil
	default:
		return nil, false, fmt.Errorf("read key: %w", err)
	}
}

// ForgetKey deletes the pinned key, permanently killing its address.
func (m *Manager) ForgetKey() error {
	err := os.Remove(m.keyPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	m.mu.Lock()
	m.pinned = false
	m.mu.Unlock()
	return nil
}

// proxyTCP splices a tunnel connection onto target, propagating half-close so
// request/response protocols that signal with EOF still work.
func proxyTCP(client net.Conn, target string, logf logger.Logf) {
	upstream, err := net.DialTimeout("tcp", target, dialTimeout)
	if err != nil {
		client.Close()
		logf("dial %s: %v", target, err)
		return
	}
	splice(client, upstream)
}

// proxyCamera splices a tunnel connection onto a camera port.
func proxyCamera(client net.Conn, port uint16, logf logger.Logf) {
	upstream, err := dialCamera(int(port))
	if err != nil {
		client.Close()
		logf("dial camera port %d: %v", port, err)
		return
	}
	splice(client, upstream)
}

func splice(client, upstream net.Conn) {
	defer client.Close()
	defer upstream.Close()

	done := make(chan struct{}, 2)
	go func() {
		io.Copy(upstream, client)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

type closeWriter interface{ CloseWrite() error }

func closeWrite(c net.Conn) {
	if cw, ok := c.(closeWriter); ok {
		cw.CloseWrite()
	}
}

func portListening(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func parsePrefixes(entries []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		p, err := netip.ParsePrefix(strings.TrimSpace(e))
		if err != nil {
			return nil, fmt.Errorf("bad prefix %q: %w", e, err)
		}
		out = append(out, p)
	}
	return out, nil
}
