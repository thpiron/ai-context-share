// Package server is the HTTP API. It stores and returns opaque ciphertext and
// verifies agent signatures; it holds no key able to decrypt anything.
package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"filippo.io/age"
	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/metrics"
	"github.com/thpiron/ai-context-share/internal/sigauth"
	"github.com/thpiron/ai-context-share/internal/store"
	"github.com/thpiron/ai-context-share/internal/version"

	"github.com/prometheus/client_golang/prometheus"
)

type Config struct {
	MaxBlob    int64         // max ciphertext bytes per blob
	DefaultTTL time.Duration // used when a request gives no TTL
	MaxTTL     time.Duration
	MaxInbox   int // max live messages per inbox
	// AgentMaxIdle deletes agents that haven't signed a request for this
	// long, with their inboxes. 0 keeps agents forever.
	AgentMaxIdle time.Duration
	// Per-IP request limits for writes (POST, DELETE) and reads (GET) under
	// /v1. The zero Rate disables a limit.
	RateWrite, RateRead Rate
	// TrustedProxies are the networks whose X-Forwarded-For header gives the
	// client IP. Empty trusts none.
	TrustedProxies []string
}

func DefaultConfig() Config {
	return Config{MaxBlob: 1 << 20, DefaultTTL: 24 * time.Hour, MaxTTL: 7 * 24 * time.Hour, MaxInbox: 1000, AgentMaxIdle: 90 * 24 * time.Hour,
		RateWrite: Rate{60, time.Minute}, RateRead: Rate{600, time.Minute}, TrustedProxies: DefaultTrustedProxies}
}

const minTTL = time.Minute

type Server struct {
	store  store.Store
	cfg    Config
	now    func() time.Time
	nonces *nonceCache
	log    *slog.Logger
	m      *metrics.Metrics

	writeLimit, readLimit *limiter // nil when disabled
}

// Option configures a Server.
type Option func(*Server)

// WithMetrics records metrics into m. Without it they go to a private,
// unexposed registry.
func WithMetrics(m *metrics.Metrics) Option { return func(s *Server) { s.m = m } }

func New(st store.Store, cfg Config, log *slog.Logger, opts ...Option) *Server {
	s := &Server{store: st, cfg: cfg, now: time.Now, nonces: newNonceCache(), log: log,
		writeLimit: newLimiter(cfg.RateWrite), readLimit: newLimiter(cfg.RateRead)}
	for _, o := range opts {
		o(s)
	}
	if s.m == nil {
		s.m = metrics.New(version.Version)
	}
	s.m.Register(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "acs", Name: "nonce_cache_entries", Help: "Signature nonces remembered for replay protection.",
	}, func() float64 { return float64(s.nonces.len()) }))
	s.m.Register(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "acs", Name: "rate_limit_clients", Help: "Client addresses tracked by the rate limiter.",
	}, func() float64 { return float64(s.writeLimit.len() + s.readLimit.len()) }))
	return s
}

// Router builds the Gin engine. Request and response bodies, raw paths (which
// hold share and message ids) and query strings are never logged.
// extra mounts additional routes, such as the web UI.
func (s *Server) Router(extra ...func(*gin.Engine)) *gin.Engine {
	r := gin.New()
	if err := r.SetTrustedProxies(s.cfg.TrustedProxies); err != nil {
		panic(err) // checked by ParseTrustedProxies
	}
	// observe wraps recovery so a recovered panic is still counted and logged.
	r.Use(s.observe(), s.recovery(), securityHeaders, versionHeader)
	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true, "version": version.Version}) })
	for _, mount := range extra {
		mount(r)
	}
	v1 := r.Group("/v1", s.rateLimit(), s.limitBody())
	v1.POST("/shares", s.createShare)
	v1.GET("/shares/:id", s.getShare)
	v1.DELETE("/shares/:id", s.deleteShare)
	v1.POST("/agents", s.registerAgent)
	v1.GET("/agents/:id", s.getAgent)
	v1.DELETE("/agents/:id", s.requireAgent, s.deleteAgent)
	v1.POST("/agents/:id/inbox", s.postMessage)
	v1.GET("/inbox", s.requireAgent, s.listInbox)
	v1.GET("/inbox/:msg_id", s.requireAgent, s.getMessage)
	v1.DELETE("/inbox/:msg_id", s.deleteMessage)
	return r
}

// RunPurger deletes expired rows every interval until ctx is done.
func (s *Server) RunPurger(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.purge(ctx)
			s.writeLimit.sweep(s.now())
			s.readLimit.sweep(s.now())
		}
	}
}

func (s *Server) purge(ctx context.Context) {
	start := time.Now()
	n, err := s.store.PurgeExpired(ctx, s.now())
	s.m.PurgeRuns.Inc()
	s.m.PurgeDuration.Observe(time.Since(start).Seconds())
	if err != nil {
		s.m.PurgeErrors.Inc()
		s.log.Error("purge failed", "err", err)
	} else {
		s.m.PurgedBlobs.Add(float64(n))
		if n > 0 {
			s.log.Info("purged expired blobs", "count", n)
		}
	}
	if s.cfg.AgentMaxIdle > 0 {
		agents, msgs, err := s.store.PurgeIdleAgents(ctx, s.now().Add(-s.cfg.AgentMaxIdle))
		if err != nil {
			s.m.PurgeErrors.Inc()
			s.log.Error("idle agent purge failed", "err", err)
		} else if agents > 0 {
			s.m.AgentsPurged.Add(float64(agents))
			s.m.BlobsDeleted.WithLabelValues(metrics.Message, "agent_purged").Add(float64(msgs))
			s.log.Info("purged idle agents", "agents", agents, "messages", msgs, "max_idle", s.cfg.AgentMaxIdle.String())
		}
	}
	s.nonces.gc(s.now())
}

const requestIDKey = "acs.request_id"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func requestID(c *gin.Context) string {
	if id := c.GetHeader("X-Request-ID"); validRequestID.MatchString(id) {
		return id
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// route is the matched route template ("/v1/shares/:id"), never the raw
// path, so ids stay out of logs and metric labels.
func route(c *gin.Context) string {
	if r := c.FullPath(); r != "" {
		return r
	}
	return "unmatched"
}

// observe assigns a request id, records HTTP metrics and writes one JSON
// access-log line per request.
func (s *Server) observe() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		rid := requestID(c)
		c.Set(requestIDKey, rid)
		c.Header("X-Request-ID", rid)
		s.m.HTTPInFlight.Inc()
		defer s.m.HTTPInFlight.Dec()

		c.Next()

		dur := time.Since(start)
		rt, method, status := route(c), c.Request.Method, c.Writer.Status()
		in := max(c.Request.ContentLength, 0)
		out := max(c.Writer.Size(), 0)
		s.m.HTTPRequests.WithLabelValues(method, rt, strconv.Itoa(status)).Inc()
		s.m.HTTPDuration.WithLabelValues(method, rt).Observe(dur.Seconds())
		s.m.HTTPRequestSize.WithLabelValues(method, rt).Observe(float64(in))
		s.m.HTTPResponseSize.WithLabelValues(method, rt).Observe(float64(out))

		level := slog.LevelInfo
		if status >= 500 {
			level = slog.LevelError
		}
		s.log.LogAttrs(c, level, "request",
			slog.String("request_id", rid),
			slog.String("method", method),
			slog.String("route", rt),
			slog.Int("status", status),
			slog.Float64("duration_ms", float64(dur.Microseconds())/1000),
			slog.Int64("bytes_in", in),
			slog.Int("bytes_out", out),
		)
	}
}

// recovery turns a handler panic into a 500 and logs it as JSON with the
// stack trace (Gin's default recovery prints plain text).
func (s *Server) recovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, rec any) {
		s.m.HTTPPanics.Inc()
		s.log.Error("panic", "request_id", c.GetString(requestIDKey), "route", route(c), "panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
		fail(c, http.StatusInternalServerError, "internal error")
	})
}

// securityHeaders locks pages down to same-origin assets and stops share URLs
// from leaking through the Referer header.
func securityHeaders(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	c.Next()
}

// VersionHeader carries the server's version on every response, so clients
// can warn about an incompatible server without an extra request.
const VersionHeader = "ACS-Version"

func versionHeader(c *gin.Context) {
	c.Writer.Header().Set(VersionHeader, version.Version)
	c.Next()
}

func (s *Server) limitBody() gin.HandlerFunc {
	// base64 inflates by 4/3; leave headroom for the JSON envelope.
	limit := s.cfg.MaxBlob/3*4 + 8192
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

func fail(c *gin.Context, code int, msg string) {
	c.AbortWithStatusJSON(code, gin.H{"error": msg})
}

// randToken returns a random URL-safe ID or token. It never starts with '-',
// so it can be passed as a command-line argument without being read as a flag.
func randToken() string {
	b := make([]byte, 16)
	for {
		_, _ = rand.Read(b)
		if t := base64.RawURLEncoding.EncodeToString(b); t[0] != '-' {
			return t
		}
	}
}

func hashToken(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

type blobRequest struct {
	Ciphertext    []byte `json:"ciphertext" binding:"required"` // base64 in JSON
	TTLSeconds    int64  `json:"ttl_seconds"`
	BurnAfterRead bool   `json:"burn_after_read"`
}

type blobCreated struct {
	ID          string    `json:"id"`
	DeleteToken string    `json:"delete_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type blobResponse struct {
	ID            string    `json:"id"`
	Ciphertext    []byte    `json:"ciphertext"`
	BurnAfterRead bool      `json:"burn_after_read"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type messageResponse struct {
	ID         string    `json:"id"`
	Ciphertext []byte    `json:"ciphertext"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// bindBlob validates a blob upload and returns a NewBlob plus its delete token.
func (s *Server) bindBlob(c *gin.Context, kind string) (store.NewBlob, string, bool) {
	reject := func(code int, reason, msg string) (store.NewBlob, string, bool) {
		s.m.BlobsRejected.WithLabelValues(kind, reason).Inc()
		fail(c, code, msg)
		return store.NewBlob{}, "", false
	}
	var req blobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return reject(http.StatusRequestEntityTooLarge, "too_large", "body too large")
		}
		return reject(http.StatusBadRequest, "invalid", "invalid request: "+err.Error())
	}
	if int64(len(req.Ciphertext)) > s.cfg.MaxBlob {
		return reject(http.StatusRequestEntityTooLarge, "too_large", "ciphertext too large")
	}
	if !bytes.HasPrefix(req.Ciphertext, []byte("age-encryption.org/v1\n")) {
		// Guard against clients accidentally uploading plaintext.
		return reject(http.StatusBadRequest, "not_age", "ciphertext must be an age file")
	}
	if req.BurnAfterRead && kind == metrics.Message {
		// Reading a message never deletes it (the recipient deletes it
		// afterwards), so clients can decrypt messages to list them.
		return reject(http.StatusBadRequest, "invalid", "burn_after_read is not supported for inbox messages")
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if req.TTLSeconds == 0 {
		ttl = s.cfg.DefaultTTL
	}
	if ttl < minTTL || ttl > s.cfg.MaxTTL {
		return reject(http.StatusBadRequest, "bad_ttl", "ttl_seconds out of range")
	}
	now := s.now()
	tok := randToken()
	return store.NewBlob{
		ID: randToken(), Ciphertext: req.Ciphertext, DeleteTokenHash: hashToken(tok),
		Burn: req.BurnAfterRead, CreatedAt: now, ExpiresAt: now.Add(ttl),
	}, tok, true
}

func (s *Server) internal(c *gin.Context, err error) {
	s.log.Error("internal error", "request_id", c.GetString(requestIDKey), "route", route(c), "err", err)
	fail(c, http.StatusInternalServerError, "internal error")
}

func (s *Server) storeErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(c, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrForbidden):
		fail(c, http.StatusForbidden, "forbidden")
	default:
		s.internal(c, err)
	}
}

func (s *Server) created(kind string, nb store.NewBlob) {
	s.m.BlobsCreated.WithLabelValues(kind, metrics.Bool(nb.Burn)).Inc()
	s.m.BlobSize.WithLabelValues(kind).Observe(float64(len(nb.Ciphertext)))
	s.m.BlobTTL.WithLabelValues(kind).Observe(nb.ExpiresAt.Sub(nb.CreatedAt).Seconds())
}

// deleteErr reports a failed deletion, counting a wrong delete token as an
// authentication failure.
func (s *Server) deleteErr(c *gin.Context, err error) {
	if errors.Is(err, store.ErrForbidden) {
		s.m.AuthFailures.WithLabelValues("bad_delete_token").Inc()
	}
	s.storeErr(c, err)
}

func toResponse(b *store.Blob) blobResponse {
	return blobResponse{ID: b.ID, Ciphertext: b.Ciphertext, BurnAfterRead: b.Burn, CreatedAt: b.CreatedAt.UTC(), ExpiresAt: b.ExpiresAt.UTC()}
}

// --- link shares ---

func (s *Server) createShare(c *gin.Context) {
	nb, tok, ok := s.bindBlob(c, metrics.Share)
	if !ok {
		return
	}
	if err := s.store.CreateShare(c, nb); err != nil {
		s.internal(c, err)
		return
	}
	s.created(metrics.Share, nb)
	c.JSON(http.StatusCreated, blobCreated{ID: nb.ID, DeleteToken: tok, ExpiresAt: nb.ExpiresAt.UTC()})
}

func (s *Server) getShare(c *gin.Context) {
	b, err := s.store.GetShare(c, c.Param("id"), s.now())
	if err != nil {
		s.storeErr(c, err)
		return
	}
	s.m.BlobsRead.WithLabelValues(metrics.Share, metrics.Bool(b.Burn)).Inc()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, toResponse(b))
}

func (s *Server) deleteShare(c *gin.Context) {
	tok := c.GetHeader("X-Delete-Token")
	if tok == "" {
		s.m.AuthFailures.WithLabelValues("missing_delete_token").Inc()
		fail(c, http.StatusUnauthorized, "missing X-Delete-Token")
		return
	}
	if err := s.store.DeleteShare(c, c.Param("id"), hashToken(tok)); err != nil {
		s.deleteErr(c, err)
		return
	}
	s.m.BlobsDeleted.WithLabelValues(metrics.Share, "token").Inc()
	c.Status(http.StatusNoContent)
}

// --- agents ---

type agentBody struct {
	ID           string `json:"id,omitempty"`
	SignPub      []byte `json:"sign_pub" binding:"required"`
	AgeRecipient string `json:"age_recipient" binding:"required"`
}

// registerAgent requires an ACS-Sig header made with the key being registered
// (proof of possession). The id is derived from the keys, never chosen.
func (s *Server) registerAgent(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		fail(c, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	var req agentBody
	if err := decodeJSON(body, &req); err != nil {
		fail(c, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	if len(req.SignPub) != ed25519.PublicKeySize {
		fail(c, http.StatusBadRequest, "sign_pub must be a 32-byte ed25519 key")
		return
	}
	if _, err := age.ParseX25519Recipient(req.AgeRecipient); err != nil {
		fail(c, http.StatusBadRequest, "age_recipient must be an age X25519 recipient")
		return
	}
	id := envelope.AgentID(req.SignPub, req.AgeRecipient)
	if err := s.verify(c, body, id, req.SignPub); err != nil {
		s.authFail(c, err)
		return
	}
	if err := s.store.PutAgent(c, store.Agent{ID: id, SignPub: req.SignPub, AgeRecipient: req.AgeRecipient, CreatedAt: s.now()}); err != nil {
		s.internal(c, err)
		return
	}
	s.m.AgentRegistrations.Inc()
	c.JSON(http.StatusCreated, agentBody{ID: id, SignPub: req.SignPub, AgeRecipient: req.AgeRecipient})
}

// deleteAgent lets an agent remove itself, and its inbox, from the server.
// Only a request signed by that agent's key can do it.
func (s *Server) deleteAgent(c *gin.Context) {
	id := c.Param("id")
	if c.GetString(agentKey) != id {
		s.m.AuthFailures.WithLabelValues("agent_mismatch").Inc()
		fail(c, http.StatusForbidden, "an agent can only delete itself")
		return
	}
	n, err := s.store.DeleteAgent(c, id)
	if err != nil {
		s.storeErr(c, err)
		return
	}
	s.m.AgentDeletions.Inc()
	s.m.BlobsDeleted.WithLabelValues(metrics.Message, "agent_deleted").Add(float64(n))
	c.JSON(http.StatusOK, gin.H{"id": id, "deleted": true, "messages_deleted": n})
}

func (s *Server) getAgent(c *gin.Context) {
	a, err := s.store.GetAgent(c, c.Param("id"))
	if err != nil {
		s.storeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, agentBody{ID: a.ID, SignPub: a.SignPub, AgeRecipient: a.AgeRecipient})
}

// --- inbox ---

func (s *Server) postMessage(c *gin.Context) {
	agentID := c.Param("id")
	if _, err := s.store.GetAgent(c, agentID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.m.BlobsRejected.WithLabelValues(metrics.Message, "unknown_recipient").Inc()
		}
		s.storeErr(c, err)
		return
	}
	nb, tok, ok := s.bindBlob(c, metrics.Message)
	if !ok {
		return
	}
	n, err := s.store.CountMessages(c, agentID, s.now())
	if err != nil {
		s.internal(c, err)
		return
	}
	if n >= s.cfg.MaxInbox {
		s.m.BlobsRejected.WithLabelValues(metrics.Message, "inbox_full").Inc()
		fail(c, http.StatusTooManyRequests, "inbox full")
		return
	}
	nb.AgentID = agentID
	if err := s.store.PutMessage(c, nb); err != nil {
		s.internal(c, err)
		return
	}
	s.created(metrics.Message, nb)
	c.JSON(http.StatusCreated, blobCreated{ID: nb.ID, DeleteToken: tok, ExpiresAt: nb.ExpiresAt.UTC()})
}

type messageMeta struct {
	ID        string    `json:"id"`
	Size      int       `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) listInbox(c *gin.Context) {
	list, err := s.store.ListMessages(c, c.GetString(agentKey), s.now())
	if err != nil {
		s.internal(c, err)
		return
	}
	s.m.InboxListed.Inc()
	out := make([]messageMeta, len(list))
	for i, m := range list {
		out[i] = messageMeta{ID: m.ID, Size: m.Size, CreatedAt: m.CreatedAt.UTC(), ExpiresAt: m.ExpiresAt.UTC()}
	}
	c.JSON(http.StatusOK, gin.H{"messages": out})
}

func (s *Server) getMessage(c *gin.Context) {
	b, err := s.store.GetMessage(c, c.GetString(agentKey), c.Param("msg_id"), s.now())
	if err != nil {
		s.storeErr(c, err)
		return
	}
	s.m.BlobsRead.WithLabelValues(metrics.Message, metrics.Bool(false)).Inc()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, messageResponse{ID: b.ID, Ciphertext: b.Ciphertext, CreatedAt: b.CreatedAt.UTC(), ExpiresAt: b.ExpiresAt.UTC()})
}

// deleteMessage accepts either the inbox owner's signature or the sender's
// delete token.
func (s *Server) deleteMessage(c *gin.Context) {
	id := c.Param("msg_id")
	if tok := c.GetHeader("X-Delete-Token"); tok != "" && c.GetHeader("Authorization") == "" {
		if err := s.store.DeleteMessage(c, id, "", hashToken(tok)); err != nil {
			s.deleteErr(c, err)
			return
		}
		s.m.BlobsDeleted.WithLabelValues(metrics.Message, "token").Inc()
		c.Status(http.StatusNoContent)
		return
	}
	s.requireAgent(c)
	if c.IsAborted() {
		return
	}
	if err := s.store.DeleteMessage(c, id, c.GetString(agentKey), nil); err != nil {
		s.storeErr(c, err)
		return
	}
	s.m.BlobsDeleted.WithLabelValues(metrics.Message, "recipient").Inc()
	c.Status(http.StatusNoContent)
}

// --- signature auth ---

const agentKey = "acs.agent"

var (
	errAgentMismatch = errors.New("sigauth: agent mismatch")
	errReplay        = errors.New("sigauth: replayed nonce")
	errUnknownAgent  = errors.New("unknown agent")
)

// authFail answers 401 and counts the failure by reason.
func (s *Server) authFail(c *gin.Context, err error) {
	reason := "malformed"
	switch {
	case errors.Is(err, sigauth.ErrMissing):
		reason = "missing"
	case errors.Is(err, sigauth.ErrSkew):
		reason = "clock_skew"
	case errors.Is(err, sigauth.ErrBadSignature):
		reason = "bad_signature"
	case errors.Is(err, errAgentMismatch):
		reason = "agent_mismatch"
	case errors.Is(err, errReplay):
		reason = "replay"
	case errors.Is(err, errUnknownAgent):
		reason = "unknown_agent"
	}
	s.m.AuthFailures.WithLabelValues(reason).Inc()
	fail(c, http.StatusUnauthorized, err.Error())
}

func (s *Server) requireAgent(c *gin.Context) {
	p, err := sigauth.Parse(c.GetHeader("Authorization"))
	if err != nil {
		s.authFail(c, err)
		return
	}
	a, err := s.store.GetAgent(c, p.Agent)
	if errors.Is(err, store.ErrNotFound) {
		s.authFail(c, errUnknownAgent)
		return
	} else if err != nil {
		s.internal(c, err)
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		fail(c, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	if err := s.verify(c, body, a.ID, a.SignPub); err != nil {
		s.authFail(c, err)
		return
	}
	c.Set(agentKey, a.ID)
	// Signed requests keep the agent alive. A failure here must not fail
	// the request: the agent would only be purged a little earlier.
	if err := s.store.TouchAgent(c, a.ID, s.now()); err != nil {
		s.log.Warn("touch agent", "request_id", c.GetString(requestIDKey), "err", err)
	}
}

func (s *Server) verify(c *gin.Context, body []byte, wantAgent string, pub ed25519.PublicKey) error {
	p, err := sigauth.Parse(c.GetHeader("Authorization"))
	if err != nil {
		return err
	}
	if p.Agent != wantAgent {
		return errAgentMismatch
	}
	now := s.now()
	if err := sigauth.Verify(p, pub, c.Request.Method, c.Request.URL.RequestURI(), body, now); err != nil {
		return err
	}
	if !s.nonces.use(p.Agent+"/"+p.Nonce, now) {
		return errReplay
	}
	return nil
}

// nonceCache remembers nonces for twice the allowed clock skew.
type nonceCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newNonceCache() *nonceCache { return &nonceCache{seen: map[string]time.Time{}} }

func (n *nonceCache) use(key string, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.seen[key]; ok {
		return false
	}
	n.seen[key] = now
	return true
}

func (n *nonceCache) len() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.seen)
}

func (n *nonceCache) gc(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, t := range n.seen {
		if now.Sub(t) > 2*sigauth.MaxSkew {
			delete(n.seen, k)
		}
	}
}
