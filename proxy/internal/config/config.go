// Package config loads proxy configuration: defaults, then YAML, then environment variables, then CLI flags.
// Secrets (the TEP API key) come from the environment only and are never printed.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen            string        `yaml:"listen"`
	OpenAIUpstream    string        `yaml:"openai_upstream"`
	AnthropicUpstream string        `yaml:"anthropic_upstream"`
	EmitEvents        bool          `yaml:"emit_events"`
	ServerURL         string        `yaml:"server_url"`
	ProjectID         int64         `yaml:"project_id"`
	UserID            string        `yaml:"user_id"`
	UserIDMode        string        `yaml:"user_id_mode"`
	Source            string        `yaml:"source"`
	BatchSize         int           `yaml:"batch_size"`
	FlushInterval     time.Duration `yaml:"flush_interval"`
	QueueSize         int           `yaml:"queue_size"`
	RetryMax          int           `yaml:"retry_max"`
	RetryBase         time.Duration `yaml:"retry_base"`
	WarningHeader     bool          `yaml:"warning_header"`
	Debug             bool          `yaml:"debug"`

	// Capture (recording to local disk) is enabled ONLY by the --capture flag. It is deliberately not settable from YAML or
	// environment variables, so it cannot be switched on by accident.
	CaptureDir         string `yaml:"-"`
	CaptureMaxMB       int    `yaml:"-"`
	CaptureRedact      bool   `yaml:"-"`
	CaptureAllowInRepo bool   `yaml:"-"`

	// APIKey is read from TEP_API_KEY only. It is never read from YAML and never printed.
	APIKey string `yaml:"-"`
}

func Defaults() Config {
	return Config{
		Listen:            "127.0.0.1:8787",
		OpenAIUpstream:    "https://api.openai.com",
		AnthropicUpstream: "https://api.anthropic.com",
		EmitEvents:        true,
		UserIDMode:        "plain",
		Source:            "unknown",
		BatchSize:         50,
		FlushInterval:     2 * time.Second,
		QueueSize:         10000,
		RetryMax:          6,
		RetryBase:         500 * time.Millisecond,
		WarningHeader:     true,
	}
}

// Load builds the effective config. args are CLI arguments (without the program name); getenv is os.Getenv in production.
func Load(args []string, getenv func(string) string) (Config, error) {
	cfg := Defaults()
	fs := flag.NewFlagSet("tep-proxy", flag.ContinueOnError)
	path := fs.String("config", getenv("TEP_CONFIG"), "path to YAML config file")
	captureDir := fs.String("capture", "", "record requests and responses to this local directory (OFF by default; recordings contain source code and secrets)")
	captureMax := fs.Int("capture-max-mb", 500, "stop capturing (never delete) once the capture directory reaches this size")
	captureRedact := fs.Bool("capture-redact", true, "best-effort redaction of well-known secret formats in recordings")
	captureInRepo := fs.Bool("capture-allow-in-repo", false, "allow the capture directory to be inside a git repository")
	flagVals := map[string]*string{}
	for _, n := range []string{"listen", "openai-upstream", "anthropic-upstream", "server-url", "project-id", "user-id",
		"user-id-mode", "source", "batch-size", "flush-interval", "queue-size", "emit-events", "warning-header", "debug"} {
		flagVals[n] = fs.String(n, "", "overrides config option (see config.example.yaml)")
	}
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}

	if *path != "" {
		raw, err := os.ReadFile(*path)
		if err != nil {
			return cfg, fmt.Errorf("config: cannot read %s: %w", *path, err)
		}
		var probe map[string]any
		if err := yaml.Unmarshal(raw, &probe); err != nil {
			return cfg, fmt.Errorf("config: invalid YAML: %w", err)
		}
		for k := range probe {
			if strings.Contains(strings.ToLower(k), "api_key") || strings.Contains(strings.ToLower(k), "secret") {
				return cfg, errors.New("config: secrets must not be put in YAML; set TEP_API_KEY in the environment")
			}
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return cfg, fmt.Errorf("config: %w", err)
		}
	}

	var errs []string
	apply := func(env, flagName string, set func(string) error) {
		if v := getenv(env); v != "" {
			if err := set(v); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", env, err))
			}
		}
		if v := *flagVals[flagName]; v != "" {
			if err := set(v); err != nil {
				errs = append(errs, fmt.Sprintf("--%s: %v", flagName, err))
			}
		}
	}
	str := func(p *string) func(string) error { return func(v string) error { *p = v; return nil } }
	num := func(p *int) func(string) error {
		return func(v string) error { n, err := strconv.Atoi(v); *p = n; return err }
	}
	boolean := func(p *bool) func(string) error {
		return func(v string) error { b, err := strconv.ParseBool(v); *p = b; return err }
	}
	apply("TEP_LISTEN", "listen", str(&cfg.Listen))
	apply("TEP_OPENAI_UPSTREAM", "openai-upstream", str(&cfg.OpenAIUpstream))
	apply("TEP_ANTHROPIC_UPSTREAM", "anthropic-upstream", str(&cfg.AnthropicUpstream))
	apply("TEP_SERVER_URL", "server-url", str(&cfg.ServerURL))
	apply("TEP_PROJECT_ID", "project-id", func(v string) error { n, err := strconv.ParseInt(v, 10, 64); cfg.ProjectID = n; return err })
	apply("TEP_USER_ID", "user-id", str(&cfg.UserID))
	apply("TEP_USER_ID_MODE", "user-id-mode", str(&cfg.UserIDMode))
	apply("TEP_SOURCE", "source", str(&cfg.Source))
	apply("TEP_BATCH_SIZE", "batch-size", num(&cfg.BatchSize))
	apply("TEP_FLUSH_INTERVAL", "flush-interval", func(v string) error { d, err := time.ParseDuration(v); cfg.FlushInterval = d; return err })
	apply("TEP_QUEUE_SIZE", "queue-size", num(&cfg.QueueSize))
	apply("TEP_EMIT_EVENTS", "emit-events", boolean(&cfg.EmitEvents))
	cfg.CaptureDir, cfg.CaptureMaxMB, cfg.CaptureRedact, cfg.CaptureAllowInRepo = *captureDir, *captureMax, *captureRedact, *captureInRepo
	apply("TEP_WARNING_HEADER", "warning-header", boolean(&cfg.WarningHeader))
	apply("TEP_DEBUG", "debug", boolean(&cfg.Debug))
	cfg.APIKey = getenv("TEP_API_KEY")
	if len(errs) > 0 {
		return cfg, errors.New("config: " + strings.Join(errs, "; "))
	}
	return cfg, cfg.Validate()
}

func (c Config) Validate() error {
	var errs []string
	if c.Listen == "" {
		errs = append(errs, "listen must not be empty")
	}
	for name, v := range map[string]string{"openai_upstream": c.OpenAIUpstream, "anthropic_upstream": c.AnthropicUpstream} {
		if err := validURL(v); err != nil {
			errs = append(errs, name+": "+err.Error())
		}
	}
	if c.UserIDMode != "plain" && c.UserIDMode != "hash" {
		errs = append(errs, `user_id_mode must be "plain" or "hash"`)
	}
	if c.BatchSize < 1 || c.BatchSize > 500 {
		errs = append(errs, "batch_size must be 1..500 (server limit)")
	}
	if c.QueueSize < 1 {
		errs = append(errs, "queue_size must be >= 1")
	}
	if c.FlushInterval <= 0 {
		errs = append(errs, "flush_interval must be > 0")
	}
	if c.RetryMax < 0 || c.RetryBase <= 0 {
		errs = append(errs, "retry_max must be >= 0 and retry_base > 0")
	}
	if c.EmitEvents {
		if err := validURL(c.ServerURL); err != nil {
			errs = append(errs, "server_url (required when emit_events is true): "+err.Error())
		}
		if c.APIKey == "" {
			errs = append(errs, "TEP_API_KEY environment variable is required when emit_events is true")
		}
	}
	if len(errs) > 0 {
		return errors.New("config invalid:\n  - " + strings.Join(errs, "\n  - "))
	}
	return nil
}

func validURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http(s) URL")
	}
	return nil
}

// ResolveUserID returns the configured user id or the OS username, before any hashing.
func (c Config) ResolveUserID() string {
	if c.UserID != "" {
		return c.UserID
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

// ApplyUserIDMode hashes the value with SHA-256 when user_id_mode is "hash"; otherwise returns it unchanged.
func (c Config) ApplyUserIDMode(v string) string {
	if c.UserIDMode == "hash" {
		sum := sha256.Sum256([]byte(v))
		return hex.EncodeToString(sum[:])
	}
	return v
}

// String renders the effective config with secrets masked, for the startup log.
func (c Config) String() string {
	key := "(unset)"
	if c.APIKey != "" {
		key = "***masked***"
	}
	return fmt.Sprintf("listen=%s openai_upstream=%s anthropic_upstream=%s emit_events=%t server_url=%s tep_api_key=%s "+
		"project_id=%d user_id=%q user_id_mode=%s source=%s batch_size=%d flush_interval=%s queue_size=%d retry_max=%d retry_base=%s warning_header=%t debug=%t",
		c.Listen, maskURL(c.OpenAIUpstream), maskURL(c.AnthropicUpstream), c.EmitEvents, maskURL(c.ServerURL), key,
		c.ProjectID, c.UserID, c.UserIDMode, c.Source, c.BatchSize, c.FlushInterval, c.QueueSize, c.RetryMax, c.RetryBase, c.WarningHeader, c.Debug)
}

func maskURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.User == nil {
		return s
	}
	u.User = url.User("***")
	return u.String()
}
