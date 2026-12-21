package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"tailscale.com/types/key"
)

// Exit node modes.
const (
	ExitNodeOff        = "off"
	ExitNodeRestricted = "restricted"
	ExitNodeFull       = "full"
)

// Auto-stop modes.
const (
	AutoStopOff      = "off"
	AutoStopIdle     = "idle"
	AutoStopAbsolute = "absolute"
)

// Config is the persisted user configuration, stored as JSON in localdata (not
// axparameter) so it works on devices without /axis-cgi/param.cgi.
type Config struct {
	AutoStart bool        `json:"autoStart"`
	Ports     []PortEntry `json:"ports"`

	// PinAddress persists the private key so the address survives restarts;
	// otherwise each start uses a fresh ephemeral key.
	PinAddress bool `json:"pinAddress"`

	ExitNodeMode  string   `json:"exitNodeMode"`
	ExitNodeAllow []string `json:"exitNodeAllow"`

	AllowedClients []string `json:"allowedClients"`

	AutoStopMode    string `json:"autoStopMode"`
	AutoStopMinutes int    `json:"autoStopMinutes"`

	DERPMapURL string `json:"derpMapUrl"`
	RegionID   int    `json:"regionId"`

	Verbose bool `json:"verbose"`

	// AccessLog logs who connects and what they reach; see accessLog.
	AccessLog bool `json:"accessLog"`

	// Hybrid uses tailcat's experimental hybrid post-quantum handshake.
	// Clients up to v0.7.0 cannot use the address it gives.
	Hybrid bool `json:"hybrid"`
}

// DefaultConfig is safe by default: nothing is exposed until Start, the
// address dies with the tunnel, and there is no exit node.
func DefaultConfig() Config {
	return Config{
		AutoStart:       false,
		Ports:           []PortEntry{"80", "443", "554", "22"},
		PinAddress:      false,
		ExitNodeMode:    ExitNodeOff,
		ExitNodeAllow:   []string{},
		AllowedClients:  []string{},
		AutoStopMode:    AutoStopOff,
		AutoStopMinutes: 60,
		Verbose:         false,
		AccessLog:       false,
		Hybrid:          false,
	}
}

// Validate normalises the config and rejects values that would produce a
// surprising tunnel. Applied to API input and to the stored config on load.
func (c *Config) Validate() error {
	forwards, err := parseForwards(c.Ports)
	if err != nil {
		return err
	}
	c.Ports = make([]PortEntry, 0, len(forwards))
	for _, f := range forwards {
		c.Ports = append(c.Ports, f.entry())
	}

	switch c.ExitNodeMode {
	case ExitNodeOff, ExitNodeRestricted, ExitNodeFull:
	default:
		return fmt.Errorf("unknown exitNodeMode %q", c.ExitNodeMode)
	}

	if c.ExitNodeMode == ExitNodeRestricted && len(c.ExitNodeAllow) == 0 {
		return fmt.Errorf("restricted exit node needs at least one allowed prefix")
	}
	for _, entry := range c.ExitNodeAllow {
		if _, err := netip.ParsePrefix(strings.TrimSpace(entry)); err != nil {
			return fmt.Errorf("exitNodeAllow %q is not a CIDR prefix: %w", entry, err)
		}
	}

	switch c.AutoStopMode {
	case AutoStopOff, AutoStopIdle, AutoStopAbsolute:
	default:
		return fmt.Errorf("unknown autoStopMode %q", c.AutoStopMode)
	}
	if c.AutoStopMode != AutoStopOff && c.AutoStopMinutes < 1 {
		return fmt.Errorf("autoStopMinutes must be at least 1")
	}

	if c.DERPMapURL != "" && !strings.HasPrefix(c.DERPMapURL, "https://") {
		return fmt.Errorf("derpMapUrl must be an https URL")
	}

	for i, k := range c.AllowedClients {
		c.AllowedClients[i] = strings.TrimSpace(k)
	}
	c.AllowedClients = slices.DeleteFunc(c.AllowedClients, func(s string) bool { return s == "" })
	return nil
}

// storedConfig is the file layout. Mappings are kept out of "ports", which
// older versions read as numbers only, so a downgrade still starts (without
// the mappings) instead of failing to parse the file.
type storedConfig struct {
	Config
	PortMappings []PortEntry `json:"portMappings,omitempty"`
}

// Store persists Config as JSON and guards concurrent access.
type Store struct {
	path string

	mu  sync.RWMutex
	cfg Config
}

func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	s := &Store{path: filepath.Join(dir, "config.json"), cfg: DefaultConfig()}

	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, s.save()
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	stored := storedConfig{Config: DefaultConfig()}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg := stored.Config
	cfg.Ports = append(cfg.Ports, stored.PortMappings...)
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("stored config is invalid: %w", err)
	}
	s.cfg = cfg
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.clone()
}

// validateClientKeys rejects allow-list entries that are not node keys. Only
// new settings are checked: a stored list is never trimmed on load, since an
// emptied list would allow every client.
func (c *Config) validateClientKeys() error {
	for _, raw := range c.AllowedClients {
		var k key.NodePublic
		if err := k.UnmarshalText([]byte(raw)); err != nil {
			return fmt.Errorf("allowed client %q is not a node key (nodekey:<64 hex digits>)", raw)
		}
	}
	return nil
}

func (s *Store) Set(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.validateClientKeys(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	return s.save()
}

// save must be called with s.mu held, or before the store is shared.
func (s *Store) save() error {
	stored := storedConfig{Config: s.cfg.clone()}
	stored.Ports = stored.Ports[:0]
	for _, e := range s.cfg.Ports {
		if strings.Contains(string(e), ":") {
			stored.PortMappings = append(stored.PortMappings, e)
		} else {
			stored.Ports = append(stored.Ports, e)
		}
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return os.Rename(tmp, s.path)
}

func (c Config) clone() Config {
	out := c
	out.Ports = slices.Clone(c.Ports)
	out.ExitNodeAllow = slices.Clone(c.ExitNodeAllow)
	out.AllowedClients = slices.Clone(c.AllowedClients)
	return out
}
