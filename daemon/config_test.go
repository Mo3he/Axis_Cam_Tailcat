package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultConfigIsSafe(t *testing.T) {
	c := DefaultConfig()
	if c.AutoStart {
		t.Error("tunnel must not start on its own by default")
	}
	if c.PinAddress {
		t.Error("key must be ephemeral by default")
	}
	if c.ExitNodeMode != ExitNodeOff {
		t.Errorf("exit node must default to off, got %q", c.ExitNodeMode)
	}
	if len(c.AllowedClients) != 0 {
		t.Error("allow-list must default to empty")
	}
	if c.AutoStopMode != AutoStopOff {
		t.Errorf("auto-stop must default to off, got %q", c.AutoStopMode)
	}
	if c.Verbose {
		t.Error("verbose logging must default to off")
	}
	if c.AccessLog {
		t.Error("access log must default to off")
	}
	if c.Hybrid {
		t.Error("hybrid mode must default to off, older clients cannot use it")
	}
	if want := []PortEntry{"80", "443", "554", "22"}; !slices.Equal(c.Ports, want) {
		t.Errorf("default ports = %v, want %v", c.Ports, want)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("default config must validate: %v", err)
	}
}

func TestValidateRejectsUnsafeOrBrokenConfigs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"port zero", func(c *Config) { c.Ports = []PortEntry{"0"} }},
		{"port too high", func(c *Config) { c.Ports = []PortEntry{"65536"} }},
		{"unknown exit node mode", func(c *Config) { c.ExitNodeMode = "maybe" }},
		{"restricted exit node with no prefixes", func(c *Config) {
			c.ExitNodeMode = ExitNodeRestricted
			c.ExitNodeAllow = nil
		}},
		{"restricted exit node with bad prefix", func(c *Config) {
			c.ExitNodeMode = ExitNodeRestricted
			c.ExitNodeAllow = []string{"192.168.1.1"}
		}},
		{"unknown auto-stop mode", func(c *Config) { c.AutoStopMode = "soon" }},
		{"auto-stop without minutes", func(c *Config) {
			c.AutoStopMode = AutoStopIdle
			c.AutoStopMinutes = 0
		}},
		{"plaintext derp url", func(c *Config) { c.DERPMapURL = "http://example.com/d.json" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := DefaultConfig()
			tt.mutate(&c)
			if err := c.Validate(); err == nil {
				t.Fatal("expected validation to fail, got nil")
			}
		})
	}
}

func TestValidateNormalises(t *testing.T) {
	c := DefaultConfig()
	c.Ports = []PortEntry{"443", "80", "443", "22"}
	c.AllowedClients = []string{"  nodekey:aa  ", "", "   "}

	if err := c.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if want := []PortEntry{"22", "80", "443"}; !slices.Equal(c.Ports, want) {
		t.Errorf("ports = %v, want deduplicated and sorted %v", c.Ports, want)
	}
	if want := []string{"nodekey:aa"}; !slices.Equal(c.AllowedClients, want) {
		t.Errorf("allowedClients = %q, want %q", c.AllowedClients, want)
	}
}

func TestStoredMappingsStayReadableByOlderVersions(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	cfg := store.Get()
	cfg.Ports = []PortEntry{"80", "8080:443", "5555:10.2.200.213:5555"}
	if err := store.Set(cfg); err != nil {
		t.Fatalf("set: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Versions before mappings decode "ports" as []int.
	var old struct {
		Ports []int `json:"ports"`
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatalf("an older version cannot parse the saved file: %v", err)
	}
	if !slices.Equal(old.Ports, []int{80}) {
		t.Errorf("old ports = %v, want [80]", old.Ports)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	want := []PortEntry{"80", "5555:10.2.200.213:5555", "8080:443"}
	if p := reopened.Get().Ports; !slices.Equal(p, want) {
		t.Errorf("ports after reload = %v, want %v", p, want)
	}
}

func TestStoreRoundTripsAndIsolatesCopies(t *testing.T) {
	dir := t.TempDir()

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if _, err := filepath.Abs(dir); err != nil {
		t.Fatal(err)
	}

	cfg := store.Get()
	cfg.Ports = []PortEntry{"8080"}
	cfg.AutoStopMode = AutoStopAbsolute
	cfg.AutoStopMinutes = 30
	if err := store.Set(cfg); err != nil {
		t.Fatalf("set: %v", err)
	}

	// Mutating a returned copy must not affect stored state.
	got := store.Get()
	got.Ports[0] = "9999"
	if store.Get().Ports[0] != "8080" {
		t.Error("Get returned a slice aliasing internal state")
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if p := reopened.Get().Ports; !slices.Equal(p, []PortEntry{"8080"}) {
		t.Errorf("ports after reload = %v, want [8080]", p)
	}
	if reopened.Get().AutoStopMinutes != 30 {
		t.Error("auto-stop minutes did not persist")
	}
}

func TestSetRejectsInvalidClientKeysButLoadKeepsThem(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	bad := DefaultConfig()
	bad.AllowedClients = []string{"nodekey:1234"}
	if err := store.Set(bad); err == nil {
		t.Fatal("an invalid client key was saved")
	}
	good := DefaultConfig()
	good.AllowedClients = []string{"nodekey:" + strings.Repeat("ab", 32)}
	if err := store.Set(good); err != nil {
		t.Fatalf("a valid client key was refused: %v", err)
	}

	// A list saved by an older version still loads unchanged.
	stored := `{"allowedClients":["nodekey:1234"],"ports":[80],"exitNodeMode":"off","autoStopMode":"off"}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(stored), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatalf("stored config no longer loads: %v", err)
	}
	if got := reloaded.Get().AllowedClients; len(got) != 1 {
		t.Fatalf("stored allow-list changed on load: %v", got)
	}
}
