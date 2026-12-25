// Package config loads credentials exclusively from the supplied JSON file.
package config

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxConfigBytes = 1 << 20

var providerIDPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

type Config struct {
	Listen                string
	APIToken              string
	RefreshInterval       time.Duration
	ActiveRefreshInterval time.Duration
	IdleRefreshInterval   time.Duration
	ActivityWindow        time.Duration
	Timeout               time.Duration
	MaxStale              time.Duration
	CacheFile             string
	Sources               []Source
}

type Source struct {
	ID                 string `json:"id"`
	Type               string `json:"type"`
	Label              string `json:"label"`
	Enabled            bool   `json:"enabled"`
	APIKey             string `json:"api_key"`
	Endpoint           string `json:"endpoint"`
	Binary             string `json:"binary"`
	ProviderInstanceID string `json:"provider_instance_id"`
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, errors.New("cannot open configuration file")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxConfigBytes+1))
	if err != nil {
		return Config{}, errors.New("cannot read configuration file")
	}
	c, err := Parse(b)
	if err != nil || c.CacheFile == "" {
		return c, err
	}
	configPath, err := filepath.Abs(path)
	if err != nil {
		return Config{}, errors.New("cannot resolve configuration path")
	}
	if !filepath.IsAbs(c.CacheFile) {
		c.CacheFile = filepath.Join(filepath.Dir(configPath), c.CacheFile)
	}
	if filepath.Clean(c.CacheFile) == configPath {
		return Config{}, errors.New("cache_file must not overwrite the configuration file")
	}
	if info, e := os.Stat(c.CacheFile); e == nil {
		if original, e := f.Stat(); e == nil && os.SameFile(info, original) {
			return Config{}, errors.New("cache_file must not overwrite the configuration file")
		}
	}
	return c, nil
}

func Parse(b []byte) (Config, error) {
	bad := func(msg string) (Config, error) { return Config{}, errors.New(msg) }
	if len(b) > MaxConfigBytes {
		return bad("configuration exceeds 1 MiB")
	}
	if err := checkJSON(b); err != nil {
		return bad("configuration must be a JSON object with lowercase keys, without duplicate keys or null values")
	}
	var raw struct {
		Listen                string           `json:"listen"`
		APIToken              string           `json:"api_token"`
		RefreshInterval       string           `json:"refresh_interval"`
		ActiveRefreshInterval string           `json:"active_refresh_interval"`
		IdleRefreshInterval   string           `json:"idle_refresh_interval"`
		ActivityWindow        string           `json:"activity_window"`
		Timeout               string           `json:"timeout"`
		MaxStale              string           `json:"max_stale"`
		CacheFile             *string          `json:"cache_file"`
		Sources               []jsontext.Value `json:"sources"`
	}
	raw.Listen, raw.RefreshInterval, raw.Timeout, raw.MaxStale = "127.0.0.1:8787", "1m", "30s", "2h"
	raw.ActiveRefreshInterval, raw.IdleRefreshInterval, raw.ActivityWindow = "5m", "1h", "1h"
	if err := strictDecode(b, &raw); err != nil {
		return bad("invalid configuration fields or types")
	}
	c := Config{Listen: raw.Listen, APIToken: raw.APIToken, Sources: make([]Source, 0, len(raw.Sources))}
	if raw.CacheFile != nil {
		c.CacheFile = *raw.CacheFile
	} else {
		cacheHome := os.Getenv("XDG_CACHE_HOME")
		if !filepath.IsAbs(cacheHome) {
			homeDir, err := os.UserHomeDir()
			if err != nil || !filepath.IsAbs(homeDir) {
				return bad("cannot resolve default cache directory; set cache_file or XDG_CACHE_HOME")
			}
			cacheHome = filepath.Join(homeDir, ".cache")
		}
		c.CacheFile = filepath.Join(cacheHome, "quota-mux", "cache.json")
	}
	if c.CacheFile != "" && !validText(c.CacheFile) {
		return bad("invalid cache_file")
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return bad("listen must be an IP address and port")
	}
	ip := net.ParseIP(host)
	p, err := strconv.Atoi(port)
	if ip == nil || err != nil || p < 1 || p > 65535 {
		return bad("listen must contain a literal IP and port 1-65535")
	}
	if !ip.IsLoopback() && c.APIToken == "" {
		return bad("non-loopback listen requires api_token")
	}
	if c.APIToken != "" && !validSecret(c.APIToken) {
		return bad("invalid api_token")
	}
	for _, item := range []struct {
		name, value string
		dst         *time.Duration
	}{
		{"refresh_interval", raw.RefreshInterval, &c.RefreshInterval}, {"timeout", raw.Timeout, &c.Timeout}, {"max_stale", raw.MaxStale, &c.MaxStale},
		{"active_refresh_interval", raw.ActiveRefreshInterval, &c.ActiveRefreshInterval},
		{"idle_refresh_interval", raw.IdleRefreshInterval, &c.IdleRefreshInterval},
		{"activity_window", raw.ActivityWindow, &c.ActivityWindow},
	} {
		d, err := time.ParseDuration(item.value)
		if err != nil || d <= 0 {
			return bad(item.name + " must be a positive duration")
		}
		*item.dst = d
	}
	if c.ActiveRefreshInterval < c.RefreshInterval || c.IdleRefreshInterval < c.ActiveRefreshInterval {
		return bad("refresh intervals must satisfy refresh_interval <= active_refresh_interval <= idle_refresh_interval")
	}
	seen := map[string]bool{}
	for i, b := range raw.Sources {
		fail := func(msg string) (Config, error) { return bad(fmt.Sprintf("source %d: %s", i+1, msg)) }
		s := Source{Enabled: true}
		if err := strictDecode(b, &s); err != nil {
			return fail("invalid fields or types")
		}
		// Omission inherits the account ID; an explicit empty string keeps
		// an account standalone, without a T3 provider association.
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(b, &fields); err != nil {
			return fail("invalid fields or types")
		}
		if _, explicit := fields["provider_instance_id"]; !explicit {
			s.ProviderInstanceID = s.ID
		}
		if !validText(s.ID) || seen[s.ID] {
			return fail("id must be nonblank and unique")
		}
		seen[s.ID] = true
		if s.Label == "" {
			s.Label = s.ID
		}
		if !validText(s.Label) || (s.ProviderInstanceID != "" && !providerIDPattern.MatchString(s.ProviderInstanceID)) {
			return fail("invalid label or provider_instance_id")
		}
		switch s.Type {
		case "antigravity":
			if s.APIKey != "" || s.Endpoint != "" {
				return fail("antigravity uses local CLI login, not api_key or endpoint")
			}
			if s.Binary != "" && !validText(s.Binary) {
				return fail("invalid binary")
			}
		case "minimax", "glm", "gingkoo":
			if s.Binary != "" {
				return fail("binary is only supported for antigravity")
			}
			if (s.Enabled || s.APIKey != "") && !validSecret(s.APIKey) {
				return fail("api_key is required and must be a valid header value")
			}
			if s.Type == "gingkoo" {
				if s.Endpoint != "" {
					return fail("gingkoo does not support a custom endpoint")
				}
				break
			}
			if s.Endpoint == "" {
				if s.Type == "minimax" {
					s.Endpoint = "https://www.minimaxi.com/v1/token_plan/remains"
				} else {
					s.Endpoint = "https://bigmodel.cn/api/monitor/usage/quota/limit"
				}
			}
			u, err := url.Parse(s.Endpoint)
			if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || (u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
				return fail("endpoint requires HTTPS (HTTP allowed only for literal loopback), without credentials, query or fragment")
			}
		default:
			return fail("unknown type")
		}
		c.Sources = append(c.Sources, s)
	}
	return c, nil
}

func validText(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\x00")
}
func validSecret(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
func strictDecode(b []byte, v any) error {
	return json.Unmarshal(b, v, json.RejectUnknownMembers(true))
}

// Walk tokens first so null values, non-lowercase keys, non-object roots, and
// excessive nesting are rejected. jsontext.Decoder natively rejects duplicate
// object names and invalid UTF-8.
func checkJSON(b []byte) error {
	d := jsontext.NewDecoder(bytes.NewReader(b))
	if d.PeekKind() != '{' {
		return errors.New("object required")
	}
	for {
		tok, err := d.ReadToken()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if d.StackDepth() > 64 {
			return errors.New("too deep")
		}
		switch tok.Kind() {
		case 'n':
			return errors.New("null")
		case '"':
			if kind, length := d.StackIndex(d.StackDepth()); kind == '{' && length%2 == 1 {
				if key := tok.String(); key != strings.ToLower(key) {
					return errors.New("non-lowercase key")
				}
			}
		}
		if d.StackDepth() == 0 {
			if _, err := d.ReadToken(); err != io.EOF {
				return errors.New("trailing input")
			}
			return nil
		}
	}
}
