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
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"filippo.io/age"
	"github.com/gin-gonic/gin"

	"ai-context-share/internal/envelope"
	"ai-context-share/internal/sigauth"
	"ai-context-share/internal/store"
)

type Config struct {
	MaxBlob    int64         // max ciphertext bytes per blob
	DefaultTTL time.Duration // used when a request gives no TTL
	MaxTTL     time.Duration
	MaxInbox   int // max live messages per inbox
}

func DefaultConfig() Config {
	return Config{MaxBlob: 1 << 20, DefaultTTL: 24 * time.Hour, MaxTTL: 7 * 24 * time.Hour, MaxInbox: 1000}
}

const minTTL = time.Minute

type Server struct {
	store  store.Store
	cfg    Config
	now    func() time.Time
	nonces *nonceCache
	log    *slog.Logger
}

func New(st store.Store, cfg Config, log *slog.Logger) *Server {
	return &Server{store: st, cfg: cfg, now: time.Now, nonces: newNonceCache(), log: log}
}

// Router builds the Gin engine. Request and response bodies are never logged.
// extra mounts additional routes, such as the web UI.
func (s *Server) Router(extra ...func(*gin.Engine)) *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery(), s.accessLog(), securityHeaders)
	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	for _, mount := range extra {
		mount(r)
	}
	v1 := r.Group("/v1", s.limitBody())
	v1.POST("/shares", s.createShare)
	v1.GET("/shares/:id", s.getShare)
	v1.DELETE("/shares/:id", s.deleteShare)
	v1.POST("/agents", s.registerAgent)
	v1.GET("/agents/:id", s.getAgent)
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
			n, err := s.store.PurgeExpired(ctx, s.now())
			if err != nil {
				s.log.Error("purge failed", "err", err)
			} else if n > 0 {
				s.log.Info("purged expired blobs", "count", n)
			}
			s.nonces.gc(s.now())
		}
	}
}

func (s *Server) accessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		s.log.Info("request", "method", c.Request.Method, "route", c.FullPath(), "status", c.Writer.Status(), "dur", time.Since(start))
	}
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

func randToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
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

// bindBlob validates a blob upload and returns a NewBlob plus its delete token.
func (s *Server) bindBlob(c *gin.Context) (store.NewBlob, string, bool) {
	var req blobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fail(c, http.StatusRequestEntityTooLarge, "body too large")
		} else {
			fail(c, http.StatusBadRequest, "invalid request: "+err.Error())
		}
		return store.NewBlob{}, "", false
	}
	if int64(len(req.Ciphertext)) > s.cfg.MaxBlob {
		fail(c, http.StatusRequestEntityTooLarge, "ciphertext too large")
		return store.NewBlob{}, "", false
	}
	if !bytes.HasPrefix(req.Ciphertext, []byte("age-encryption.org/v1\n")) {
		// Guard against clients accidentally uploading plaintext.
		fail(c, http.StatusBadRequest, "ciphertext must be an age file")
		return store.NewBlob{}, "", false
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if req.TTLSeconds == 0 {
		ttl = s.cfg.DefaultTTL
	}
	if ttl < minTTL || ttl > s.cfg.MaxTTL {
		fail(c, http.StatusBadRequest, "ttl_seconds out of range")
		return store.NewBlob{}, "", false
	}
	now := s.now()
	tok := randToken()
	return store.NewBlob{
		ID: randToken(), Ciphertext: req.Ciphertext, DeleteTokenHash: hashToken(tok),
		Burn: req.BurnAfterRead, CreatedAt: now, ExpiresAt: now.Add(ttl),
	}, tok, true
}

func (s *Server) internal(c *gin.Context, err error) {
	s.log.Error("internal error", "route", c.FullPath(), "err", err)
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

func toResponse(b *store.Blob) blobResponse {
	return blobResponse{ID: b.ID, Ciphertext: b.Ciphertext, BurnAfterRead: b.Burn, CreatedAt: b.CreatedAt.UTC(), ExpiresAt: b.ExpiresAt.UTC()}
}

// --- link shares ---

func (s *Server) createShare(c *gin.Context) {
	nb, tok, ok := s.bindBlob(c)
	if !ok {
		return
	}
	if err := s.store.CreateShare(c, nb); err != nil {
		s.internal(c, err)
		return
	}
	c.JSON(http.StatusCreated, blobCreated{ID: nb.ID, DeleteToken: tok, ExpiresAt: nb.ExpiresAt.UTC()})
}

func (s *Server) getShare(c *gin.Context) {
	b, err := s.store.GetShare(c, c.Param("id"), s.now())
	if err != nil {
		s.storeErr(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, toResponse(b))
}

func (s *Server) deleteShare(c *gin.Context) {
	tok := c.GetHeader("X-Delete-Token")
	if tok == "" {
		fail(c, http.StatusUnauthorized, "missing X-Delete-Token")
		return
	}
	if err := s.store.DeleteShare(c, c.Param("id"), hashToken(tok)); err != nil {
		s.storeErr(c, err)
		return
	}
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
		fail(c, http.StatusUnauthorized, err.Error())
		return
	}
	if err := s.store.PutAgent(c, store.Agent{ID: id, SignPub: req.SignPub, AgeRecipient: req.AgeRecipient, CreatedAt: s.now()}); err != nil {
		s.internal(c, err)
		return
	}
	c.JSON(http.StatusCreated, agentBody{ID: id, SignPub: req.SignPub, AgeRecipient: req.AgeRecipient})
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
		s.storeErr(c, err)
		return
	}
	nb, tok, ok := s.bindBlob(c)
	if !ok {
		return
	}
	n, err := s.store.CountMessages(c, agentID, s.now())
	if err != nil {
		s.internal(c, err)
		return
	}
	if n >= s.cfg.MaxInbox {
		fail(c, http.StatusTooManyRequests, "inbox full")
		return
	}
	nb.AgentID = agentID
	if err := s.store.PutMessage(c, nb); err != nil {
		s.internal(c, err)
		return
	}
	c.JSON(http.StatusCreated, blobCreated{ID: nb.ID, DeleteToken: tok, ExpiresAt: nb.ExpiresAt.UTC()})
}

type messageMeta struct {
	ID            string    `json:"id"`
	Size          int       `json:"size"`
	BurnAfterRead bool      `json:"burn_after_read"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

func (s *Server) listInbox(c *gin.Context) {
	list, err := s.store.ListMessages(c, c.GetString(agentKey), s.now())
	if err != nil {
		s.internal(c, err)
		return
	}
	out := make([]messageMeta, len(list))
	for i, m := range list {
		out[i] = messageMeta{ID: m.ID, Size: m.Size, BurnAfterRead: m.Burn, CreatedAt: m.CreatedAt.UTC(), ExpiresAt: m.ExpiresAt.UTC()}
	}
	c.JSON(http.StatusOK, gin.H{"messages": out})
}

func (s *Server) getMessage(c *gin.Context) {
	b, err := s.store.GetMessage(c, c.GetString(agentKey), c.Param("msg_id"), s.now())
	if err != nil {
		s.storeErr(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, toResponse(b))
}

// deleteMessage accepts either the inbox owner's signature or the sender's
// delete token.
func (s *Server) deleteMessage(c *gin.Context) {
	id := c.Param("msg_id")
	if tok := c.GetHeader("X-Delete-Token"); tok != "" && c.GetHeader("Authorization") == "" {
		if err := s.store.DeleteMessage(c, id, "", hashToken(tok)); err != nil {
			s.storeErr(c, err)
			return
		}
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
	c.Status(http.StatusNoContent)
}

// --- signature auth ---

const agentKey = "acs.agent"

func (s *Server) requireAgent(c *gin.Context) {
	p, err := sigauth.Parse(c.GetHeader("Authorization"))
	if err != nil {
		fail(c, http.StatusUnauthorized, err.Error())
		return
	}
	a, err := s.store.GetAgent(c, p.Agent)
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusUnauthorized, "unknown agent")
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
		fail(c, http.StatusUnauthorized, err.Error())
		return
	}
	c.Set(agentKey, a.ID)
}

func (s *Server) verify(c *gin.Context, body []byte, wantAgent string, pub ed25519.PublicKey) error {
	p, err := sigauth.Parse(c.GetHeader("Authorization"))
	if err != nil {
		return err
	}
	if p.Agent != wantAgent {
		return errors.New("sigauth: agent mismatch")
	}
	now := s.now()
	if err := sigauth.Verify(p, pub, c.Request.Method, c.Request.URL.RequestURI(), body, now); err != nil {
		return err
	}
	if !s.nonces.use(p.Agent+"/"+p.Nonce, now) {
		return errors.New("sigauth: replayed nonce")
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

func (n *nonceCache) gc(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, t := range n.seen {
		if now.Sub(t) > 2*sigauth.MaxSkew {
			delete(n.seen, k)
		}
	}
}
