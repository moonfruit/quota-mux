package collect

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"quota-mux/internal/config"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHTTPAccountsUseOwnKey(t *testing.T) {
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Accept") != "application/json" {
			t.Error("wrong request")
		}
		pct := 0
		switch r.Header.Get("Authorization") {
		case "Bearer account-a":
			pct = 75
		case "Bearer account-b":
			pct = 25
		default:
			t.Error("wrong key")
		}
		fmt.Fprintf(w, `{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_remaining_percent":%d}]}`, pct)
	}))
	srv.Start()
	c := New()
	var wg sync.WaitGroup
	for key, want := range map[string]float64{"account-a": 25, "account-b": 75} {
		wg.Go(func() {
			r, e := c.Collect(t.Context(), config.Source{Type: "minimax", APIKey: key, Endpoint: srv.URL})
			if e != nil {
				t.Error(e)
				return
			}
			if r.Windows[0].UsedPercent != want {
				t.Error("account mixed up")
			}
		})
	}
	wg.Wait()
}
func TestHTTPFailuresBoundedAndSanitized(t *testing.T) {
	for _, mode := range []string{"unauthorized", "redirect", "large", "invalid", "slow"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "unauthorized":
					http.Error(w, "secret-key", 401)
				case "redirect":
					http.Redirect(w, r, "/target?secret-key", 302)
				case "large":
					fmt.Fprint(w, strings.Repeat("x", (4<<20)+1))
				case "invalid":
					fmt.Fprint(w, "secret-key")
				case "slow":
					<-r.Context().Done()
				}
			}))
			srv.Start()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			_, e := New().Collect(ctx, config.Source{Type: "minimax", Endpoint: srv.URL, APIKey: "secret-key"})
			if e == nil || strings.Contains(e.Error(), "secret-key") {
				t.Fatalf("unsafe/missing error: %v", e)
			}
		})
	}
}

func TestProbeStripsProxyCredentials(t *testing.T) {
	// Go caches proxy settings on first use. Check in a fresh process.
	if os.Getenv("AGY_TEST_PROXY") != "1" {
		t.Setenv("AGY_TEST_PROXY", "1")
		t.Setenv("HTTPS_PROXY", "http://test:secret@localhost:8123")
		t.Setenv("NO_PROXY", "example.org")
		cmd := exec.Command(os.Args[0], "-test.run=^TestProbeStripsProxyCredentials$")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return
	}
	req, err := http.NewRequest(http.MethodGet, "https://daily-cloudcode-pa.googleapis.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := New().agyTransport.Proxy(req)
	if err != nil || proxy == nil || proxy.User != nil || proxy.Host != "localhost:8123" {
		t.Fatal("expected anonymous proxy")
	}
}

func agyCollector(t *testing.T) *Collector {
	t.Helper()
	c := New()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("reachability probe sent an application request")
	}))
	t.Cleanup(srv.Close)
	c.agyTransport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	c.agyTransport.TLSClientConfig.ServerName = "example.com"
	c.agyTransport.Proxy = nil
	c.agyTransport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "daily-cloudcode-pa.googleapis.com:443" {
			t.Errorf("unexpected probe target %s", address)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("missing probe deadline")
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return c
}

func TestUnreachableServiceSkipsAgy(t *testing.T) {
	c := New()
	c.agyTransport.Proxy = nil
	c.agyTransport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("network unreachable")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	marker := filepath.Join(dir, "invoked")
	t.Setenv("AGY_TEST_MARKER", marker)
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\ntouch \"$AGY_TEST_MARKER\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := c.Collect(t.Context(), config.Source{Type: "antigravity", Binary: path})
	if !errors.Is(err, ErrHTTP) {
		t.Fatalf("got %v, want ErrHTTP", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("agy ran while its service was unreachable")
	}
}

func TestCommandFixedArgumentsAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	write := func(body string) {
		t.Helper()
		if e := os.WriteFile(path, []byte("#!/usr/bin/env bash\n"+body), 0700); e != nil {
			t.Fatal(e)
		}
	}
	write("[[ $# == 2 && $1 == 'usage' && $2 == '--json' ]] || exit 9\ncat <<'JSON'\n" + string(fixture(t, "antigravity")) + "\nJSON\n")
	r, e := agyCollector(t).Collect(t.Context(), config.Source{Type: "antigravity", Binary: path})
	if e != nil || len(r.Windows) != 4 {
		t.Fatalf("%v %v", r, e)
	}
	for _, body := range []string{"echo secret-key >&2; exit 1", "while true; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done", "exec sleep 10"} {
		write(body)
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		_, e := agyCollector(t).Collect(ctx, config.Source{Type: "antigravity", Binary: path})
		cancel()
		if e == nil || strings.Contains(e.Error(), "secret-key") {
			t.Fatalf("unsafe/missing error: %v", e)
		}
	}
}

func TestCommandOutputLimitCannotBeBypassedByReaderFrom(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	if e := os.WriteFile(path, []byte("#!/usr/bin/env bash\nhead -c 4194305 /dev/zero\n"), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, e := runCommand(ctx, path)
	if e != ErrTooLarge {
		t.Fatalf("want output-limit error, got %v", e)
	}
}

func TestCommandAcceptsExactOutputLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	if e := os.WriteFile(path, []byte("#!/usr/bin/env bash\nhead -c 4194304 /dev/zero\n"), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	b, e := runCommand(ctx, path)
	if e != nil || len(b) != 4194304 {
		t.Fatalf("exact-limit output: length=%d err=%v", len(b), e)
	}
}
