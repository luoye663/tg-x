package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReleaseCache(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			fmt.Fprint(w, "["+strings.Repeat(`{"tag_name":"v1.9.0"},`, 99)+`{"tag_name":"v2.0.0-rc.1"}]`)
		case 2:
			if r.URL.Query().Get("page") != "2" {
				t.Error("missing second page")
			}
			fmt.Fprint(w, `[{"tag_name":"v3.0.0","draft":true},{"tag_name":"v4.0.0","prerelease":true},{"tag_name":"v5"},{"tag_name":"v6.0.0+build"},{"tag_name":"v1.10.0"}]`)
		default:
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	var c releaseCache
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := c.get(server.URL); got != "v1.10.0" {
				t.Errorf("latest = %q", got)
			}
		})
	}
	wg.Wait()
	if requests.Load() != 2 {
		t.Fatal("repeated refresh")
	}
	c.next = time.Time{}
	if c.get(server.URL) != "v1.10.0" || c.get(server.URL) != "v1.10.0" || requests.Load() != 3 {
		t.Fatal("failed to retain cached version after rate limit")
	}
}

func TestVersionInfo(t *testing.T) {
	for current, want := range map[string]bool{"dev": false, "v1.9.0": true, "v1.10.0-rc.1": true, "v1.10.0": false, "v1.11.0-rc.1": false} {
		if versionInfo(current, "v1.10.0")["updateAvailable"] != want {
			t.Error(current)
		}
	}
	if info := versionInfo("v1.0.0", ""); info["releaseUrl"] != "" || info["updateAvailable"] != false {
		t.Fatal(info)
	}
}
