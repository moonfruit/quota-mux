package collect

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"quota-mux/internal/config"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHTTPAccountsUseOwnKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer srv.Close()
	c := New()
	var wg sync.WaitGroup
	for key, want := range map[string]float64{"account-a": 25, "account-b": 75} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := c.Collect(context.Background(), config.Source{Type: "minimax", APIKey: key, Endpoint: srv.URL})
			if e != nil {
				t.Error(e)
				return
			}
			if r.Windows[0].UsedPercent != want {
				t.Error("account mixed up")
			}
		}()
	}
	wg.Wait()
}
func TestHTTPFailuresBoundedAndSanitized(t *testing.T) {
	for _, mode := range []string{"unauthorized", "redirect", "large", "invalid", "slow"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			_, e := New().Collect(ctx, config.Source{Type: "minimax", Endpoint: srv.URL, APIKey: "secret-key"})
			if e == nil || strings.Contains(e.Error(), "secret-key") {
				t.Fatalf("unsafe/missing error: %v", e)
			}
		})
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
	write("[[ $# == 4 && $1 == '-p' && $2 == '/usage' && $3 == '--output-format' && $4 == 'json' ]] || exit 9\ncat <<'JSON'\n" + string(fixture(t, "antigravity")) + "\nJSON\n")
	r, e := New().Collect(context.Background(), config.Source{Type: "antigravity", Binary: path})
	if e != nil || len(r.Windows) != 4 {
		t.Fatalf("%v %v", r, e)
	}
	for _, body := range []string{"echo secret-key >&2; exit 1", "while true; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done", "exec sleep 10"} {
		write(body)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_, e := New().Collect(ctx, config.Source{Type: "antigravity", Binary: path})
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	b, e := runCommand(ctx, path)
	if e != nil || len(b) != 4194304 {
		t.Fatalf("exact-limit output: length=%d err=%v", len(b), e)
	}
}
