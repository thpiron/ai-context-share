// Command acs-server runs the ai-context-share API. It stores only ciphertext.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/metrics"
	"github.com/thpiron/ai-context-share/internal/server"
	"github.com/thpiron/ai-context-share/internal/store"
	"github.com/thpiron/ai-context-share/internal/version"
	"github.com/thpiron/ai-context-share/internal/web"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// days is a time.Duration flag that also accepts whole days ("90d").
type days struct{ d *time.Duration }

func (f days) String() string {
	if f.d == nil {
		return ""
	}
	if *f.d > 0 && *f.d%(24*time.Hour) == 0 {
		return strconv.FormatInt(int64(*f.d/(24*time.Hour)), 10) + "d"
	}
	return f.d.String()
}

func (f days) Set(s string) error {
	d, err := parseDays(s)
	if err == nil {
		*f.d = d
	}
	return err
}

// parseDays parses "90d", "0" or any time.ParseDuration value ("2160h").
func parseDays(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		v, err := strconv.ParseInt(n, 10, 32)
		if err != nil || v < 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(v) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q (use e.g. 90d, 2160h or 0)", s)
	}
	return d, nil
}

// newLogger builds the process logger: JSON lines on stderr by default.
func newLogger(format, level string) (*slog.Logger, error) {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("bad log level %q (want debug, info, warn or error)", level)
	}
	opts := &slog.HandlerOptions{Level: lv}
	var h slog.Handler
	switch strings.ToLower(format) {
	case "json":
		h = slog.NewJSONHandler(os.Stderr, opts)
	case "text":
		h = slog.NewTextHandler(os.Stderr, opts)
	default:
		return nil, fmt.Errorf("bad log format %q (want json or text)", format)
	}
	return slog.New(h).With("service", "acs-server", "version", version.Version), nil
}

// serve runs hs on ln until ctx is done, then shuts it down gracefully.
func serve(ctx context.Context, hs *http.Server, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// listen binds addr now, so a busy port fails at startup.
func listen(log *slog.Logger, what, addr string) net.Listener {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Error("listen", "server", what, "addr", addr, "err", err)
		os.Exit(1)
	}
	log.Info("listening", "server", what, "addr", ln.Addr().String())
	return ln
}

// rateFlag is a flag.Value for a server.Rate.
type rateFlag struct{ r *server.Rate }

func (f rateFlag) String() string {
	if f.r == nil {
		return ""
	}
	return f.r.String()
}

func (f rateFlag) Set(s string) error {
	r, err := server.ParseRate(s)
	if err == nil {
		*f.r = r
	}
	return err
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "agents" {
		os.Exit(agentsCmd(os.Args[2:], os.Stdout, os.Stderr))
	}
	def := server.DefaultConfig()
	maxBlob, _ := strconv.ParseInt(env("ACS_MAX_BLOB", strconv.FormatInt(def.MaxBlob, 10)), 10, 64)
	maxTTL, err := time.ParseDuration(env("ACS_MAX_TTL", def.MaxTTL.String()))
	if err != nil {
		slog.Error("bad ACS_MAX_TTL", "err", err)
		os.Exit(2)
	}
	maxInbox, _ := strconv.Atoi(env("ACS_MAX_INBOX", strconv.Itoa(def.MaxInbox)))
	agentMaxIdle, err := parseDays(env("ACS_AGENT_MAX_IDLE", "90d"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "acs-server: ACS_AGENT_MAX_IDLE:", err)
		os.Exit(2)
	}

	rateWrite, err := server.ParseRate(env("ACS_RATE_LIMIT_WRITE", def.RateWrite.String()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "acs-server: ACS_RATE_LIMIT_WRITE:", err)
		os.Exit(2)
	}
	rateRead, err := server.ParseRate(env("ACS_RATE_LIMIT_READ", def.RateRead.String()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "acs-server: ACS_RATE_LIMIT_READ:", err)
		os.Exit(2)
	}

	addr := flag.String("addr", env("ACS_ADDR", ":8080"), "listen address (ACS_ADDR)")
	flag.Var(rateFlag{&rateWrite}, "rate-limit-write", "per-IP limit on POST and DELETE requests, such as 60/m; 0 disables (ACS_RATE_LIMIT_WRITE)")
	flag.Var(rateFlag{&rateRead}, "rate-limit-read", "per-IP limit on GET requests to the API, such as 600/m; 0 disables (ACS_RATE_LIMIT_READ)")
	trusted := flag.String("trusted-proxies", env("ACS_TRUSTED_PROXIES", "default"), "comma-separated IPs or CIDR networks whose X-Forwarded-For gives the client IP; default: loopback and private networks; none: no proxy (ACS_TRUSTED_PROXIES)")
	dsn := flag.String("db", env("ACS_DB", "sqlite://acs.db"), "database: sqlite://path or postgres://... (ACS_DB)")
	flag.Int64Var(&maxBlob, "max-blob", maxBlob, "max ciphertext bytes per blob (ACS_MAX_BLOB)")
	flag.DurationVar(&maxTTL, "max-ttl", maxTTL, "max time to live (ACS_MAX_TTL)")
	flag.IntVar(&maxInbox, "max-inbox", maxInbox, "max live messages per inbox (ACS_MAX_INBOX)")
	flag.Var(days{&agentMaxIdle}, "agent-max-idle", "delete agents, and their inboxes, after this long without a signed request; e.g. 90d, 2160h; 0 keeps them forever (ACS_AGENT_MAX_IDLE)")
	publicURL := flag.String("public-url", env("ACS_PUBLIC_URL", ""), "external base URL shown on the web pages (ACS_PUBLIC_URL; default: from request)")
	distDir := flag.String("dist-dir", env("ACS_DIST_DIR", ""), "directory of prebuilt acs binaries to offer for download (ACS_DIST_DIR)")
	metricsAddr := flag.String("metrics-addr", env("ACS_METRICS_ADDR", ":9090"), "Prometheus /metrics listen address, separate from the API; empty disables (ACS_METRICS_ADDR)")
	logFormat := flag.String("log-format", env("ACS_LOG_FORMAT", "json"), "log format: json or text (ACS_LOG_FORMAT)")
	logLevel := flag.String("log-level", env("ACS_LOG_LEVEL", "info"), "log level: debug, info, warn or error (ACS_LOG_LEVEL)")
	flag.Parse()
	proxies, err := server.ParseTrustedProxies(*trusted)
	if err != nil {
		fmt.Fprintln(os.Stderr, "acs-server: trusted proxies:", err)
		os.Exit(2)
	}

	log, err := newLogger(*logFormat, *logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "acs-server:", err)
		os.Exit(2)
	}
	// Route the standard library logger (used by net/http and some
	// dependencies) through the same JSON handler.
	slog.SetDefault(log)
	errLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dsn)
	if err != nil {
		log.Error("open store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter, gin.DefaultErrorWriter = io.Discard, errLog.Writer()
	m := metrics.New(version.Version)
	m.WatchStore(st, 5*time.Second)
	cfg := server.Config{MaxBlob: maxBlob, DefaultTTL: min(def.DefaultTTL, maxTTL), MaxTTL: maxTTL, MaxInbox: maxInbox, AgentMaxIdle: agentMaxIdle,
		RateWrite: rateWrite, RateRead: rateRead, TrustedProxies: proxies}
	ui, err := web.New(web.Config{PublicURL: *publicURL, DistDir: *distDir, OnDownload: func(f string) { m.Downloads.WithLabelValues(f).Inc() },
		MaxBlob: cfg.MaxBlob, MaxTTL: cfg.MaxTTL})
	if err != nil {
		log.Error("web ui", "err", err)
		os.Exit(1)
	}
	log.Info("web ui ready", "binaries", len(ui.Binaries()))
	if agentMaxIdle > 0 {
		log.Info("idle agents will be purged", "max_idle", days{&agentMaxIdle}.String())
	} else {
		log.Info("idle agent purge disabled")
	}
	log.Info("rate limits", "write", rateWrite.String(), "read", rateRead.String(), "trusted_proxies", len(proxies))
	srv := server.New(st, cfg, log, server.WithMetrics(m))
	go srv.RunPurger(ctx, time.Minute)

	if *metricsAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", m.Handler())
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
		ms := &http.Server{Handler: mux, ErrorLog: errLog, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: time.Minute}
		mln := listen(log, "metrics", *metricsAddr)
		go func() {
			if err := serve(ctx, ms, mln); err != nil {
				log.Error("metrics server", "err", err)
			}
		}()
	}

	hs := &http.Server{Handler: srv.Router(ui.Register), ErrorLog: errLog, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: time.Minute}
	if err := serve(ctx, hs, listen(log, "api", *addr)); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
	log.Info("stopped")
}
