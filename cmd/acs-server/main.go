// Command acs-server runs the ai-context-share API. It stores only ciphertext.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"ai-context-share/internal/server"
	"ai-context-share/internal/store"
	"ai-context-share/internal/web"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	def := server.DefaultConfig()
	maxBlob, _ := strconv.ParseInt(env("ACS_MAX_BLOB", strconv.FormatInt(def.MaxBlob, 10)), 10, 64)
	maxTTL, err := time.ParseDuration(env("ACS_MAX_TTL", def.MaxTTL.String()))
	if err != nil {
		slog.Error("bad ACS_MAX_TTL", "err", err)
		os.Exit(2)
	}
	maxInbox, _ := strconv.Atoi(env("ACS_MAX_INBOX", strconv.Itoa(def.MaxInbox)))

	addr := flag.String("addr", env("ACS_ADDR", ":8080"), "listen address (ACS_ADDR)")
	dsn := flag.String("db", env("ACS_DB", "sqlite://acs.db"), "database: sqlite://path or postgres://... (ACS_DB)")
	flag.Int64Var(&maxBlob, "max-blob", maxBlob, "max ciphertext bytes per blob (ACS_MAX_BLOB)")
	flag.DurationVar(&maxTTL, "max-ttl", maxTTL, "max time to live (ACS_MAX_TTL)")
	flag.IntVar(&maxInbox, "max-inbox", maxInbox, "max live messages per inbox (ACS_MAX_INBOX)")
	publicURL := flag.String("public-url", env("ACS_PUBLIC_URL", ""), "external base URL shown on the web pages (ACS_PUBLIC_URL; default: from request)")
	distDir := flag.String("dist-dir", env("ACS_DIST_DIR", ""), "directory of prebuilt acs binaries to offer for download (ACS_DIST_DIR)")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dsn)
	if err != nil {
		log.Error("open store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	gin.SetMode(gin.ReleaseMode)
	cfg := server.Config{MaxBlob: maxBlob, DefaultTTL: min(def.DefaultTTL, maxTTL), MaxTTL: maxTTL, MaxInbox: maxInbox}
	ui, err := web.New(web.Config{PublicURL: *publicURL, DistDir: *distDir})
	if err != nil {
		log.Error("web ui", "err", err)
		os.Exit(1)
	}
	log.Info("web ui ready", "binaries", len(ui.Binaries()))
	srv := server.New(st, cfg, log)
	go srv.RunPurger(ctx, time.Minute)

	hs := &http.Server{Addr: *addr, Handler: srv.Router(ui.Register), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, WriteTimeout: time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("listening", "addr", *addr)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
