// Package config loads credentials exclusively from the supplied JSON file.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const MaxConfigBytes = 1 << 20

type Config struct {
	Listen          string
	APIToken        string
	RefreshInterval time.Duration
	Timeout         time.Duration
	MaxStale        time.Duration
	Sources         []Source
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
	return Parse(b)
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
		Listen          string            `json:"listen"`
		APIToken        string            `json:"api_token"`
		RefreshInterval string            `json:"refresh_interval"`
		Timeout         string            `json:"timeout"`
		MaxStale        string            `json:"max_stale"`
		Sources         []json.RawMessage `json:"sources"`
	}
	raw.Listen, raw.RefreshInterval, raw.Timeout, raw.MaxStale = "127.0.0.1:8787", "60s", "30s", "15m"
	if err := strictDecode(b, &raw); err != nil {
		return bad("invalid configuration fields or types")
	}
	c := Config{Listen: raw.Listen, APIToken: raw.APIToken, Sources: make([]Source, 0, len(raw.Sources))}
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
	} {
		d, err := time.ParseDuration(item.value)
		if err != nil || d <= 0 {
			return bad(item.name + " must be a positive duration")
		}
		*item.dst = d
	}
	seen := map[string]bool{}
	for i, b := range raw.Sources {
		fail := func(msg string) (Config, error) { return bad(fmt.Sprintf("source %d: %s", i+1, msg)) }
		s := Source{Enabled: true}
		if err := strictDecode(b, &s); err != nil {
			return fail("invalid fields or types")
		}
		if !validText(s.ID) || seen[s.ID] {
			return fail("id must be nonblank and unique")
		}
		seen[s.ID] = true
		if s.Label == "" {
			s.Label = s.ID
		}
		if !validText(s.Label) || (s.ProviderInstanceID != "" && !validText(s.ProviderInstanceID)) {
			return fail("invalid label or provider_instance_id")
		}
		switch s.Type {
		case "antigravity":
			if s.APIKey != "" || s.Endpoint != "" {
				return fail("antigravity uses local CLI login, not api_key or endpoint")
			}
			if s.Binary == "" {
				s.Binary = "agy"
			}
			if !validText(s.Binary) {
				return fail("invalid binary")
			}
		case "minimax", "glm":
			if s.Binary != "" {
				return fail("binary is only supported for antigravity")
			}
			if (s.Enabled && s.APIKey == "") || (s.APIKey != "" && !validSecret(s.APIKey)) {
				return fail("api_key is required and must be a valid header value")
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
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Walk tokens first so encoding/json cannot silently accept duplicate keys or null.
func checkJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if len(bytes.TrimSpace(b)) == 0 || bytes.TrimSpace(b)[0] != '{' {
		return errors.New("object required")
	}
	var value func(int) error
	value = func(depth int) error {
		if depth > 64 {
			return errors.New("too deep")
		}
		tok, err := d.Token()
		if err != nil {
			return err
		}
		if tok == nil {
			return errors.New("null")
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				key, ok := k.(string)
				if !ok || key != strings.ToLower(key) || seen[key] {
					return errors.New("duplicate key")
				}
				seen[key] = true
				if e = value(depth + 1); e != nil {
					return e
				}
			}
		case '[':
			for d.More() {
				if e := value(depth + 1); e != nil {
					return e
				}
			}
		default:
			return errors.New("invalid delimiter")
		}
		_, err = d.Token()
		return err
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing input")
	}
	return nil
}
