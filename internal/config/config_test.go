package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageStripMetadataDefaultsAndUpdates(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	path := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(path, []byte("image:\n  retention_days: 15\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ImageStripMetadata() || cfg.Public()["image_strip_metadata"] != true {
		t.Fatal("metadata stripping should default to enabled")
	}
	if _, err := cfg.Update(map[string]any{"base_url": "http://example.test"}); err != nil {
		t.Fatal(err)
	}
	if !cfg.ImageStripMetadata() || !cfg.Account.AutoRemoveInvalid || !cfg.Cache.Enabled ||
		!cfg.Cache.StreamCache || !cfg.Cache.NormalizeMessages || !cfg.Cache.DropAdjacentDuplicates {
		t.Fatalf("unrelated update lost defaults: image=%v account=%+v cache=%+v",
			cfg.ImageStripMetadata(), cfg.Account, cfg.Cache)
	}
	for _, enable := range []bool{false, true} {
		state, err := cfg.Update(map[string]any{"image_strip_metadata": enable})
		if err != nil || cfg.ImageStripMetadata() != enable || state["image_strip_metadata"] != enable {
			t.Fatalf("update to %t: state=%v err=%v", enable, state["image_strip_metadata"], err)
		}
		if _, err := cfg.Update(map[string]any{"global_system_prompt": "test"}); err != nil {
			t.Fatal(err)
		}
		reloaded, err := Load(path)
		if err != nil || cfg.ImageStripMetadata() != enable || reloaded.ImageStripMetadata() != enable {
			t.Fatalf("explicit setting %t did not persist: %v", enable, err)
		}
	}
}

func TestValidateBind(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "0.0.0.0", "::1", "::", "fe80::1%eth0", "localhost"} {
		if err := validateBind(value); err != nil {
			t.Errorf("validateBind(%q) = %v", value, err)
		}
	}
	for _, value := range []string{"127.0.0.1:8080", "localhost:3000", "[::1]", "1.2.3.4/24", "127.0.0.1 192.168.1.1"} {
		if err := validateBind(value); err == nil {
			t.Errorf("validateBind(%q) = nil, want error", value)
		}
	}
}

func TestLoadBind(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	t.Setenv("PORT", "3999")
	path := filepath.Join(t.TempDir(), "config.yaml")

	t.Setenv("BIND_ADDR", " 127.0.0.1 ")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "127.0.0.1" || cfg.Port != "3999" {
		t.Fatalf("Bind = %q, Port = %q", cfg.Bind, cfg.Port)
	}

	t.Setenv("BIND_ADDR", "127.0.0.1:8080")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "PORT") {
		t.Fatalf("Load error = %v, want hint about PORT", err)
	}
}
