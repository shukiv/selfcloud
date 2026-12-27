// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
)

// ip6w: an IPv6 client's per-address limits also count its /56 and /48.

func TestWideAddressKeys(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		ip   string
		want []string
	}{
		{"ipv4", "192.0.2.7", nil},
		{"ipv6", "2001:db8:1:2:3::1", []string{"2001:db8:1::/56", "2001:db8:1::/48"}},
		{"ipv6 with a high /56 byte", "2001:db8:1:ff00::1", []string{"2001:db8:1:ff00::/56", "2001:db8:1::/48"}},
		{"ipv4-mapped", "::ffff:192.0.2.7", nil},
		{"unknown", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			info := &reqInfo{}
			if c.ip != "" {
				info.ip = netip.MustParseAddr(c.ip)
			}
			r := httptest.NewRequest("GET", "/", nil).WithContext(context.WithValue(context.Background(), ctxKey{}, info))
			if got := wideAddressKeys(r); !slices.Equal(got, c.want) {
				t.Errorf("wideAddressKeys(%q) = %v, want %v", c.ip, got, c.want)
			}
		})
	}
}

// verifyFrom sends a verify request, a route limited by verify.ip, from remoteAddr and returns the status.
func verifyFrom(t *testing.T, s *Server, remoteAddr string) int {
	t.Helper()
	return remoteCall(t, s, "POST", "/api/v1/auth/verify", remoteAddr, map[string]any{"token": "x"}).Code
}

// v6 is the address of a host in the /64 whose fourth group is g, inside 2001:db8:1::/48.
func v6(g int) string { return fmt.Sprintf("[2001:db8:1:%x::1]:4000", g) }

func newWideServer(t *testing.T) *Server {
	t.Helper()
	return newTestServerWith(t, &mail.Recorder{}, func(cfg *config.Config) { cfg.RateLimit.PerIPPerMinute = 2 })
}

func TestWideBudgetsStopRotatingInsideAnAllocation(t *testing.T) {
	t.Parallel()
	t.Run("/56", func(t *testing.T) {
		s := newWideServer(t)
		// Sixteen distinct /64s of one /56 pass: 8 x the budget of 2.
		for g := 0; g < 16; g++ {
			if code := verifyFrom(t, s, v6(g)); code == http.StatusTooManyRequests {
				t.Fatalf("request %d from its own /64 was limited before the /56 budget was spent", g+1)
			}
		}
		if code := verifyFrom(t, s, v6(16)); code != http.StatusTooManyRequests {
			t.Errorf("fresh /64 of the spent /56: status %d, want 429", code)
		}
		// Another /56 of the same /48 still has its own budget.
		if code := verifyFrom(t, s, v6(0x100)); code == http.StatusTooManyRequests {
			t.Errorf("another /56 of the /48: limited, want its own budget")
		}
	})
	t.Run("/48", func(t *testing.T) {
		s := newWideServer(t)
		// 8 /56s x 16 = 128 requests, 64 x the budget of 2: the /48 is spent while every /56 is not.
		for k := 0; k < 8; k++ {
			for j := 0; j < 16; j++ {
				if code := verifyFrom(t, s, v6(k<<8|j)); code == http.StatusTooManyRequests {
					t.Fatalf("/56 %d request %d limited before the /48 budget was spent", k, j+1)
				}
			}
		}
		if code := verifyFrom(t, s, v6(8<<8)); code != http.StatusTooManyRequests {
			t.Errorf("fresh /56 of the spent /48: status %d, want 429", code)
		}
	})
}

func TestWideBudgetsLeaveIPv4Alone(t *testing.T) {
	t.Parallel()
	s := newWideServer(t)
	for i := 0; i < 2; i++ {
		if code := verifyFrom(t, s, "192.0.2.10:4000"); code == http.StatusTooManyRequests {
			t.Fatalf("request %d limited", i+1)
		}
	}
	if code := verifyFrom(t, s, "192.0.2.10:4000"); code != http.StatusTooManyRequests {
		t.Errorf("third request: status %d, want 429", code)
	}
	if code := verifyFrom(t, s, "192.0.2.11:4000"); code == http.StatusTooManyRequests {
		t.Errorf("another IPv4 address: limited")
	}
}

// A refusal by a wide bucket spends nothing in the narrow one, and is logged with the limiter, the bucket and its key.
func TestWideRefusalSpendsNothingNarrowAndIsLogged(t *testing.T) {
	t.Parallel()
	s := newWideServer(t)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := frozenLimitInstant
	s.limitClock = func() time.Time { return now }
	for g := 0x10; g < 0x10+16; g++ {
		verifyFrom(t, s, v6(g))
	}
	// Five refusals within one minute: one line, for the first.
	for _, g := range []int{5, 6, 7, 8, 9} {
		if code := verifyFrom(t, s, v6(g)); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429 from the spent /56", code)
		}
	}
	b := s.limits["verify.ip"].buckets["2001:db8:1:5::/64"]
	if b == nil {
		t.Fatal("no narrow bucket for the refused /64")
	}
	if got := b.lim.TokensAt(s.limitClock()); got != 2 {
		t.Errorf("narrow bucket holds %v tokens after the wide refusal, want its whole budget of 2", got)
	}
	for _, want := range []string{"wide address rate limit refused", "limiter=verify.ip", "bucket=/56", "key=2001:db8:1::/56", "refused=1"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs.String())
		}
	}
	if n := strings.Count(logs.String(), "wide address rate limit refused"); n != 1 {
		t.Fatalf("%d log lines for 5 refusals in one minute, want 1:\n%s", n, logs.String())
	}
	// A minute on the /56 has refilled. Spend it again, then refuse once more: the second line covers the four refusals
	// after the first line and this one.
	now = now.Add(61 * time.Second)
	for g := 0x20; g < 0x20+16; g++ {
		verifyFrom(t, s, v6(g))
	}
	if code := verifyFrom(t, s, v6(10)); code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429 from the spent /56", code)
	}
	if n := strings.Count(logs.String(), "wide address rate limit refused"); n != 2 || !strings.Contains(logs.String(), "refused=5") {
		t.Errorf("want a second line with refused=5, got:\n%s", logs.String())
	}
}

func TestEveryLimiterHasWideTwins(t *testing.T) {
	t.Parallel()
	s := newWideServer(t)
	n := 0
	for name, l := range s.limits {
		if strings.HasSuffix(name, addrWide56) || strings.HasSuffix(name, addrWide48) {
			continue
		}
		n++
		for suffix, factor := range map[string]int{addrWide56: addrWide56Factor, addrWide48: addrWide48Factor} {
			w := s.limits[name+suffix]
			if w == nil {
				t.Errorf("limiter %q has no %s twin", name, suffix)
				continue
			}
			if w.burst != l.burst*factor || w.limit != l.limit*rate.Limit(factor) {
				t.Errorf("limiter %q%s: burst %d rate %v, want %d x the narrow one", name, suffix, w.burst, w.limit, factor)
			}
		}
	}
	if n == 0 || len(s.limits) != 3*n {
		t.Errorf("%d narrow limiters, %d in all", n, len(s.limits))
	}
}

// The client address is the forwarded one only from a trusted proxy (clientIP, set in middleware.go from
// trusted_proxies and client_ip_header); the narrow and the wide keys follow it.
func TestWideKeysFollowTheClientAddressNotTheProxy(t *testing.T) {
	t.Parallel()
	s := newWideServer(t)
	prefixes, err := config.ParsePrefixes([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	s.trusted = prefixes
	send := func(peer, forwarded string) {
		req := httptest.NewRequest("POST", "/api/v1/auth/verify", strings.NewReader(`{"token":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", forwarded)
		req.RemoteAddr = peer
		s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}
	keys := func(name string) []string {
		var ks []string
		for k := range s.limits[name].buckets {
			ks = append(ks, k)
		}
		return ks
	}
	// A trusted proxy forwards a client.
	send("10.0.0.2:4000", "2001:db8:1:2::9")
	for name, want := range map[string]string{"verify.ip": "2001:db8:1:2::/64", "verify.ip/56": "2001:db8:1::/56", "verify.ip/48": "2001:db8:1::/48"} {
		if got := keys(name); !slices.Equal(got, []string{want}) {
			t.Errorf("trusted proxy: %s keys %v, want [%s]", name, got, want)
		}
	}
	// An untrusted peer that sends the header is keyed on its own address.
	send("[2001:db8:9:8::1]:4000", "2001:db8:7:7::1")
	for name, want := range map[string]string{"verify.ip": "2001:db8:9:8::/64", "verify.ip/56": "2001:db8:9::/56", "verify.ip/48": "2001:db8:9::/48"} {
		if got := keys(name); !slices.Contains(got, want) || slices.Contains(got, strings.ReplaceAll(want, "9", "7")) {
			t.Errorf("untrusted peer: %s keys %v, want %s and no forwarded key", name, got, want)
		}
	}
}
