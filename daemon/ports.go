package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// PortEntry is one "Forwarded TCP ports" entry as typed: "80", "8080:80" or
// "5555:10.2.200.213:5555". In JSON a plain port is a number, as it was before
// mappings existed, and a mapping is a string.
type PortEntry string

// UnmarshalJSON accepts a number or a string. The content is checked by
// Config.Validate, so a bad entry gets a clear message.
func (e *PortEntry) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*e = PortEntry(s)
		return nil
	}
	*e = PortEntry(data)
	return nil
}

func (e PortEntry) MarshalJSON() ([]byte, error) {
	if p, err := strconv.ParseUint(string(e), 10, 16); err == nil {
		return strconv.AppendUint(nil, p, 10), nil
	}
	return json.Marshal(string(e))
}

// forward is a parsed PortEntry.
type forward struct {
	port       uint16 // port served on the tunnel
	mapped     bool   // false for a plain port
	host       string // LAN host, or "" for the camera itself
	targetPort uint16
}

// target is the part after the served port: "80" or "10.2.200.213:5555".
func (f forward) target() string {
	p := strconv.Itoa(int(f.targetPort))
	if f.host == "" {
		return p
	}
	return net.JoinHostPort(f.host, p)
}

func (f forward) entry() PortEntry {
	p := strconv.Itoa(int(f.port))
	if !f.mapped {
		return PortEntry(p)
	}
	return PortEntry(p + ":" + f.target())
}

var (
	hostnameRx    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	numericLastRx = regexp.MustCompile(`(^|\.)[0-9]+$`)
)

func parsePort(s, entry string) (uint16, error) {
	p, err := strconv.ParseUint(s, 10, 16)
	if errors.Is(err, strconv.ErrRange) || (err == nil && p == 0) {
		return 0, fmt.Errorf("forwarded port %q: %s is out of range (1-65535)", entry, s)
	}
	if err != nil {
		return 0, fmt.Errorf("forwarded port %q: %q is not a port number", entry, s)
	}
	return uint16(p), nil
}

// parseForward follows parsePortSet and parsePortTarget in tailcat's
// cmd/tailcat, which is a main package and cannot be imported. Port ranges,
// service names and Unix sockets are not supported here, and host names are
// checked more strictly so a typo is refused when saving.
func parseForward(e PortEntry) (forward, error) {
	entry := strings.TrimSpace(string(e))
	portStr, target, mapped := strings.Cut(entry, ":")
	port, err := parsePort(portStr, entry)
	if err != nil {
		return forward{}, err
	}
	if !mapped {
		return forward{port: port, targetPort: port}, nil
	}

	f := forward{port: port, mapped: true}
	if !strings.Contains(target, ":") && !strings.Contains(target, "/") {
		f.targetPort, err = parsePort(target, entry)
		return f, err
	}

	// Upstream reads a target starting with "unix:" or "/" as a socket path.
	if strings.HasPrefix(target, "unix:") || strings.HasPrefix(target, "/") {
		return forward{}, fmt.Errorf("forwarded port %q: Unix sockets are not supported", entry)
	}
	host, targetPort, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return forward{}, fmt.Errorf("forwarded port %q: target %q is not a port or host:port (IPv6 hosts need brackets)", entry, target)
	}
	if _, err := netip.ParseAddr(host); err != nil && (!hostnameRx.MatchString(host) || numericLastRx.MatchString(host)) {
		return forward{}, fmt.Errorf("forwarded port %q: %q is not a valid IP address or host name", entry, host)
	}
	if f.targetPort, err = parsePort(targetPort, entry); err != nil {
		return forward{}, err
	}
	// Upstream's "8080:80" means localhost:80, so both spellings are the camera.
	if !strings.EqualFold(host, "localhost") {
		f.host = host
	}
	return f, nil
}

// parseForwards returns one forward per served port, sorted by port. As in
// upstream, a mapping replaces a plain entry for the same port, and two
// different mappings of one port are an error.
func parseForwards(entries []PortEntry) ([]forward, error) {
	byPort := map[uint16]forward{}
	for _, e := range entries {
		f, err := parseForward(e)
		if err != nil {
			return nil, err
		}
		prev, dup := byPort[f.port]
		if dup && prev.mapped && f.mapped && prev != f {
			return nil, fmt.Errorf("forwarded port %d is mapped to both %s and %s", f.port, prev.target(), f.target())
		}
		if !dup || f.mapped {
			byPort[f.port] = f
		}
	}
	out := make([]forward, 0, len(byPort))
	for _, f := range byPort {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b forward) int { return cmp.Compare(a.port, b.port) })
	return out, nil
}
