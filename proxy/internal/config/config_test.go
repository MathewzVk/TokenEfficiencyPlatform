package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func writeYAML(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var okEnv = map[string]string{"TEP_API_KEY": "tep_supersecret", "TEP_SERVER_URL": "http://localhost:8080"}

func TestPrecedenceYAMLThenEnvThenFlags(t *testing.T) {
	y := writeYAML(t, "listen: 1.1.1.1:1\nsource: yaml\nbatch_size: 10\nflush_interval: 5s\n")
	e := map[string]string{"TEP_API_KEY": "k", "TEP_SERVER_URL": "http://s", "TEP_SOURCE": "env", "TEP_BATCH_SIZE": "20"}
	cfg, err := Load([]string{"--config=" + y, "--batch-size=30"}, env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "1.1.1.1:1" || cfg.Source != "env" || cfg.BatchSize != 30 || cfg.FlushInterval != 5*time.Second {
		t.Fatalf("precedence wrong: %s", cfg)
	}
}

func TestAPIKeyInYAMLIsRefused(t *testing.T) {
	y := writeYAML(t, "api_key: tep_leak\n")
	_, err := Load([]string{"--config=" + y}, env(okEnv))
	if err == nil || !strings.Contains(err.Error(), "TEP_API_KEY") || strings.Contains(err.Error(), "tep_leak") {
		t.Fatalf("expected refusal without echoing the secret, got %v", err)
	}
}

func TestUnknownYAMLFieldFailsFast(t *testing.T) {
	if _, err := Load([]string{"--config=" + writeYAML(t, "lisen: x\n")}, env(okEnv)); err == nil {
		t.Fatal("typo in YAML must fail")
	}
}

func TestValidationFailsFastWithClearMessages(t *testing.T) {
	_, err := Load(nil, env(map[string]string{"TEP_USER_ID_MODE": "weird", "TEP_BATCH_SIZE": "9999"}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"user_id_mode", "batch_size", "TEP_API_KEY", "server_url"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q: %v", want, err)
		}
	}
}

func TestEmitDisabledNeedsNoServerOrKey(t *testing.T) {
	if _, err := Load([]string{"--emit-events=false"}, env(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveConfigStringMasksSecrets(t *testing.T) {
	cfg, err := Load(nil, env(okEnv))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = "http://user:pw@host:1"
	s := cfg.String()
	for _, secret := range []string{"tep_supersecret", "pw@"} {
		if strings.Contains(s, secret) {
			t.Fatalf("config string leaks %q: %s", secret, s)
		}
	}
	if !strings.Contains(s, "masked") {
		t.Fatalf("expected masked marker: %s", s)
	}
}

func TestUserIDModeHashIsSHA256OfValue(t *testing.T) {
	c := Defaults()
	c.UserIDMode = "hash"
	// sha256("alice")
	if got := c.ApplyUserIDMode("alice"); got != "2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90" {
		t.Fatalf("got %s", got)
	}
	c.UserIDMode = "plain"
	if c.ApplyUserIDMode("alice") != "alice" {
		t.Fatal("plain mode must not alter")
	}
}

func TestWarningHeaderDefaultsOnAndCanBeDisabledByEnvOrFlag(t *testing.T) {
	cfg, err := Load(nil, env(okEnv))
	if err != nil || !cfg.WarningHeader {
		t.Fatalf("default must be on: %v %+v", err, cfg.WarningHeader)
	}
	e := map[string]string{"TEP_API_KEY": "k", "TEP_SERVER_URL": "http://s", "TEP_WARNING_HEADER": "false"}
	if cfg, _ = Load(nil, env(e)); cfg.WarningHeader {
		t.Fatal("env must disable it")
	}
	if cfg, _ = Load([]string{"--warning-header=true"}, env(e)); !cfg.WarningHeader {
		t.Fatal("flag overrides env")
	}
}
