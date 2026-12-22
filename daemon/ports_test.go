package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseForwardValid(t *testing.T) {
	tests := []struct {
		in   PortEntry
		want forward
		out  PortEntry
	}{
		{"80", forward{port: 80, targetPort: 80}, "80"},
		{" 65535 ", forward{port: 65535, targetPort: 65535}, "65535"},
		{"8080:80", forward{port: 8080, mapped: true, targetPort: 80}, "8080:80"},
		{"8080:localhost:80", forward{port: 8080, mapped: true, targetPort: 80}, "8080:80"},
		{"5555:10.2.200.213:5555", forward{5555, true, "10.2.200.213", 5555}, "5555:10.2.200.213:5555"},
		{"5555:android.lan:5556", forward{5555, true, "android.lan", 5556}, "5555:android.lan:5556"},
		{"5555:[fd7a::1]:5555", forward{5555, true, "fd7a::1", 5555}, "5555:[fd7a::1]:5555"},
	}
	for _, tt := range tests {
		got, err := parseForward(tt.in)
		if err != nil {
			t.Errorf("parseForward(%q): %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("parseForward(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
		if e := got.entry(); e != tt.out {
			t.Errorf("parseForward(%q).entry() = %q, want %q", tt.in, e, tt.out)
		}
	}
}

func TestParseForwardInvalid(t *testing.T) {
	tests := map[PortEntry]string{
		"":                         "not a port number",
		"0":                        "out of range",
		"65536":                    "out of range",
		"99999999999999999999999":  "out of range",
		"-1":                       "not a port number",
		"80.5":                     "not a port number",
		"garbage":                  "not a port number",
		"8000-8010":                "not a port number",
		"null":                     "not a port number",
		":80":                      "not a port number",
		"http:10.2.200.213:80":     "not a port number",
		"0:80":                     "out of range",
		"70000:80":                 "out of range",
		"8080:":                    "not a port number",
		"8080:0":                   "out of range",
		"8080:65536":               "out of range",
		"5555::5555":               "not a port or host:port",
		"5555:10.2.200.213":        "not a port number",
		"5555:10.2.200.213:":       "not a port number",
		"5555:10.2.200.213:0":      "out of range",
		"5555:10.2.200.213:99999":  "out of range",
		"5555:10.2.200.2133:5555":  "not a valid IP address",
		"5555:bad host:5555":       "not a valid IP address",
		"5555:fd7a::1:5555":        "need brackets",
		"8022:/run/app.sock":       "Unix sockets",
		"8022:unix:/run/app.sock":  "Unix sockets",
		"8080:http://10.0.0.1:80/": "not a port or host:port",
	}
	for in, want := range tests {
		if f, err := parseForward(in); err == nil {
			t.Errorf("parseForward(%q) = %+v, want an error", in, f)
		} else if !strings.Contains(err.Error(), want) {
			t.Errorf("parseForward(%q) error = %q, want it to contain %q", in, err, want)
		}
	}
}

func TestParseForwardsDuplicates(t *testing.T) {
	// A mapping wins over a plain entry in either order, as in upstream.
	for _, in := range [][]PortEntry{
		{"8080", "8080:80", "22"},
		{"8080:80", "22", "8080", "8080:localhost:80"},
	} {
		c := DefaultConfig()
		c.Ports = in
		if err := c.Validate(); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if want := []PortEntry{"22", "8080:80"}; !slices.Equal(c.Ports, want) {
			t.Errorf("%q normalised to %q, want %q", in, c.Ports, want)
		}
	}
	_, err := parseForwards([]PortEntry{"5555:10.0.0.1:80", "5555:10.0.0.2:80"})
	if err == nil || !strings.Contains(err.Error(), "mapped to both") {
		t.Errorf("conflicting mappings: error = %v", err)
	}
}

// Plain ports stay JSON numbers, so settings saved by older versions load and
// are written back in the same form.
func TestStoredPortsFormat(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(`{"ports":[80,443]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	if cfg.AccessLog {
		t.Error("access log is on for settings saved without it")
	}
	if cfg.Hybrid {
		t.Error("hybrid mode is on for settings saved without it")
	}
	check := func(ports []PortEntry, want string) {
		t.Helper()
		if got, err := json.Marshal(ports); err != nil || string(got) != want {
			t.Errorf("ports JSON = %s (%v), want %s", got, err, want)
		}
	}
	check(cfg.Ports, `[80,443]`)

	cfg.Ports = append(cfg.Ports, "5555:10.2.200.213:5555")
	if err := store.Set(cfg); err != nil {
		t.Fatal(err)
	}
	if store, err = NewStore(dir); err != nil {
		t.Fatal(err)
	}
	check(store.Get().Ports, `[80,443,"5555:10.2.200.213:5555"]`)
}

func TestSettingsAPIPorts(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	api := newAPI(store, NewManager(store, dir))
	post := func(body string) (int, string) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(body))
		r.Header.Set(actionHeader, "save")
		api.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	if code, body := post(`{"ports":[80,"443","8080:80"],"accessLog":true,"hybrid":true}`); code != http.StatusOK {
		t.Fatalf("valid ports: %d %s", code, body)
	}
	want := []PortEntry{"80", "443", "8080:80"}
	if got := store.Get(); !slices.Equal(got.Ports, want) || !got.AccessLog || !got.Hybrid {
		t.Errorf("stored ports %q, accessLog %v, hybrid %v", got.Ports, got.AccessLog, got.Hybrid)
	}

	for _, bad := range []string{`"5555::5555"`, `70000`, `-1`, `null`, `{}`, `"x"`} {
		code, body := post(`{"ports":[` + bad + `]}`)
		if code != http.StatusBadRequest || !strings.Contains(body, "forwarded port") {
			t.Errorf("ports [%s]: %d %s", bad, code, body)
		}
	}
	if got := store.Get().Ports; !slices.Equal(got, want) {
		t.Errorf("a refused save changed the stored ports to %q", got)
	}
}

func TestPortInfo(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			io.Copy(io.Discard, c)
			c.Close()
		}
	}()
	local := forward{port: 1, mapped: true, targetPort: uint16(ln.Addr().(*net.TCPAddr).Port)}
	if got := portInfo(local); !got.Listening || got.LAN || got.Target != local.target() {
		t.Errorf("local mapping: %+v", got)
	}
	want := PortInfo{Port: 5555, Target: "10.2.200.213:80", LAN: true}
	if got := portInfo(forward{5555, true, "10.2.200.213", 80}); got != want {
		t.Errorf("LAN mapping: %+v, want %+v", got, want)
	}
}
