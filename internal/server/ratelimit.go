package server

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

// Rate is a number of requests per period, per client IP address. The burst
// is a third of N, at least 1. The zero Rate disables limiting.
type Rate struct {
	N   int
	Per time.Duration
}

func (r Rate) String() string {
	if r.N == 0 {
		return "0"
	}
	unit := map[time.Duration]string{time.Second: "s", time.Minute: "m", time.Hour: "h"}[r.Per]
	return fmt.Sprintf("%d/%s", r.N, unit)
}

func (r Rate) burst() int { return max(r.N/3, 1) }

// ParseRate parses "60/m", "10/s", "1000/h", or "0" to disable.
func ParseRate(s string) (Rate, error) {
	s = strings.TrimSpace(s)
	if s == "0" || s == "" {
		return Rate{}, nil
	}
	n, unit, ok := strings.Cut(s, "/")
	per := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour}[unit]
	count, err := strconv.Atoi(n)
	if !ok || per == 0 || err != nil || count < 0 {
		return Rate{}, errors.New("want <requests>/<s|m|h>, such as 60/m, or 0 to disable")
	}
	return Rate{N: count, Per: per}, nil
}

// DefaultTrustedProxies are the networks whose X-Forwarded-For header is
// believed: loopback and private ranges, where a local reverse proxy or a
// Docker network sits.
var DefaultTrustedProxies = []string{"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}

// ParseTrustedProxies parses a comma-separated list of IP addresses and CIDR
// networks. "none" trusts no proxy; "default" means DefaultTrustedProxies.
func ParseTrustedProxies(s string) ([]string, error) {
	switch strings.TrimSpace(s) {
	case "", "default":
		return DefaultTrustedProxies, nil
	case "none":
		return nil, nil
	}
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		p = strings.TrimSpace(p)
		if _, _, err := net.ParseCIDR(p); err != nil && net.ParseIP(p) == nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR network", p)
		}
		out = append(out, p)
	}
	return out, nil
}

const (
	limiterIdle = 10 * time.Minute // forget a client after this long
	limiterMax  = 100_000          // clients tracked at once; the rest share one bucket
)

// limiter holds one token bucket per client. Keys are IPv4 addresses or IPv6
// /64 prefixes, which is what one IPv6 user usually gets. They live in
// memory only, and are never logged.
type limiter struct {
	r        Rate
	mu       sync.Mutex
	clients  map[string]*client
	overflow *rate.Limiter
}

type client struct {
	l    *rate.Limiter
	seen time.Time
}

func newLimiter(r Rate) *limiter {
	if r.N == 0 {
		return nil
	}
	return &limiter{r: r, clients: map[string]*client{}, overflow: r.newBucket()}
}

func (r Rate) newBucket() *rate.Limiter {
	return rate.NewLimiter(rate.Limit(float64(r.N)/r.Per.Seconds()), r.burst())
}

// allow takes a token for key, or says how long to wait for one.
func (l *limiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	c, ok := l.clients[key]
	switch {
	case ok:
	case len(l.clients) < limiterMax:
		c = &client{l: l.r.newBucket()}
		l.clients[key] = c
	default:
		c = &client{l: l.overflow}
	}
	c.seen = now
	l.mu.Unlock()
	res := c.l.ReserveN(now, 1)
	if d := res.DelayFrom(now); d > 0 {
		res.CancelAt(now)
		return false, d
	}
	return true, 0
}

// sweep forgets clients idle for limiterIdle; their buckets are full again by then.
func (l *limiter) sweep(now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, c := range l.clients {
		if now.Sub(c.seen) > limiterIdle {
			delete(l.clients, k)
		}
	}
}

func (l *limiter) len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.clients)
}

func clientKey(ip string) string {
	addr := net.ParseIP(ip)
	if addr == nil {
		return ip
	}
	if v4 := addr.To4(); v4 != nil {
		return v4.String()
	}
	return addr.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// rateLimit applies the write limit to POST and DELETE, and the read limit to
// everything else under /v1.
func (s *Server) rateLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		l, class := s.readLimit, "read"
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			l, class = s.writeLimit, "write"
		}
		if l == nil {
			c.Next()
			return
		}
		if ok, wait := l.allow(clientKey(c.ClientIP()), s.now()); !ok {
			s.m.RateLimited.WithLabelValues(class).Inc()
			c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			fail(c, http.StatusTooManyRequests, "rate limited")
			return
		}
		c.Next()
	}
}
