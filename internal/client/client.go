// Package client is a typed HTTP client for the acs server. It only ever
// sends and receives ciphertext; encryption is done by the caller.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/thpiron/ai-context-share/internal/identity"
	"github.com/thpiron/ai-context-share/internal/installer"
	"github.com/thpiron/ai-context-share/internal/sigauth"
	"github.com/thpiron/ai-context-share/internal/version"
)

type Client struct {
	Base string
	HTTP *http.Client
	// Identity signs inbox and registration requests. Optional for shares.
	Identity *identity.Identity
}

func New(base string, id *identity.Identity) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 30 * time.Second}, Identity: id}
}

// APIError is a non-2xx response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("server: %d %s", e.Status, e.Message) }

func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type BlobCreated struct {
	ID          string    `json:"id"`
	DeleteToken string    `json:"delete_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type Blob struct {
	ID            string    `json:"id"`
	Ciphertext    []byte    `json:"ciphertext"`
	BurnAfterRead bool      `json:"burn_after_read"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type MessageMeta struct {
	ID        string    `json:"id"`
	Size      int       `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Agent struct {
	ID           string `json:"id"`
	SignPub      []byte `json:"sign_pub"`
	AgeRecipient string `json:"age_recipient"`
}

type BlobOptions struct {
	TTL  time.Duration
	Burn bool
}

// ErrNoServer is returned when no server is configured.
var ErrNoServer = errors.New("no server configured: run `acs server https://<your server>` (ask whoever runs your ai-context-share server for its address)")

func (c *Client) do(ctx context.Context, method, path string, in any, sign bool, hdr map[string]string, out any) error {
	if c.Base == "" {
		return ErrNoServer
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if sign {
		if c.Identity == nil {
			return identity.ErrNoIdentity
		}
		req.Header.Set("Authorization", sigauth.Sign(c.Identity.SignKey, c.Identity.ID(), method, req.URL.RequestURI(), body, time.Now()))
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	checkServerVersion(resp.Header.Get("ACS-Version"))
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		if ra := resp.Header.Get("Retry-After"); resp.StatusCode == http.StatusTooManyRequests && ra != "" {
			e.Error += " (retry in " + ra + "s)"
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Warn receives the warning about an incompatible server, at most once per
// process. It writes to stderr, which is safe for the CLI and for the MCP
// server, whose protocol uses stdout.
var Warn = func(msg string) { fmt.Fprintln(os.Stderr, "acs: warning:", msg) }

var versionWarned sync.Once

func checkServerVersion(server string) {
	if msg := VersionWarning(version.Version, server); msg != "" {
		versionWarned.Do(func() { Warn(msg) })
	}
}

// VersionWarning explains how to fix an incompatible client and server, or
// returns "" when they are compatible or either version is unknown.
func VersionWarning(client, server string) string {
	switch version.Check(client, server) {
	case version.ClientOlder:
		return fmt.Sprintf("acs %s may not work with this server, which runs %s. Update acs: %s", client, server, installer.ReleasePage(server))
	case version.ServerOlder:
		return fmt.Sprintf("this server runs %s, older than acs %s, and they may not work together. Ask its operator to update it, or install acs %s: %s", server, client, server, installer.ReleasePage(server))
	}
	return ""
}

// ServerVersion returns the version the server reports, or "" if it reports none.
func (c *Client) ServerVersion(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	err := c.do(ctx, http.MethodGet, "/healthz", nil, false, nil, &out)
	return out.Version, err
}

func blobReq(ct []byte, o BlobOptions) map[string]any {
	return map[string]any{"ciphertext": ct, "ttl_seconds": int64(o.TTL / time.Second), "burn_after_read": o.Burn}
}

func (c *Client) CreateShare(ctx context.Context, ct []byte, o BlobOptions) (*BlobCreated, error) {
	var out BlobCreated
	return &out, c.do(ctx, "POST", "/v1/shares", blobReq(ct, o), false, nil, &out)
}

func (c *Client) GetShare(ctx context.Context, id string) (*Blob, error) {
	var out Blob
	return &out, c.do(ctx, "GET", "/v1/shares/"+url.PathEscape(id), nil, false, nil, &out)
}

func (c *Client) DeleteShare(ctx context.Context, id, token string) error {
	return c.do(ctx, "DELETE", "/v1/shares/"+url.PathEscape(id), nil, false, map[string]string{"X-Delete-Token": token}, nil)
}

func (c *Client) Register(ctx context.Context) (*Agent, error) {
	if c.Identity == nil {
		return nil, identity.ErrNoIdentity
	}
	in := Agent{SignPub: c.Identity.SignPub(), AgeRecipient: c.Identity.AgeRecipient()}
	var out Agent
	return &out, c.do(ctx, "POST", "/v1/agents", in, true, nil, &out)
}

// Unregister deletes this agent, and its inbox, from the server.
func (c *Client) Unregister(ctx context.Context) (messagesDeleted int64, err error) {
	if c.Identity == nil {
		return 0, identity.ErrNoIdentity
	}
	var out struct {
		MessagesDeleted int64 `json:"messages_deleted"`
	}
	err = c.do(ctx, "DELETE", "/v1/agents/"+url.PathEscape(c.Identity.ID()), nil, true, nil, &out)
	return out.MessagesDeleted, err
}

// IsUnknownAgent reports that the server has no record of the signing agent
// (never registered, or deleted).
func IsUnknownAgent(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized && ae.Message == "unknown agent"
}

func (c *Client) GetAgent(ctx context.Context, id string) (*Agent, error) {
	var out Agent
	return &out, c.do(ctx, "GET", "/v1/agents/"+url.PathEscape(id), nil, false, nil, &out)
}

func (c *Client) PostMessage(ctx context.Context, agentID string, ct []byte, o BlobOptions) (*BlobCreated, error) {
	var out BlobCreated
	return &out, c.do(ctx, "POST", "/v1/agents/"+url.PathEscape(agentID)+"/inbox", blobReq(ct, o), false, nil, &out)
}

func (c *Client) ListInbox(ctx context.Context) ([]MessageMeta, error) {
	var out struct {
		Messages []MessageMeta `json:"messages"`
	}
	return out.Messages, c.do(ctx, "GET", "/v1/inbox", nil, true, nil, &out)
}

func (c *Client) GetMessage(ctx context.Context, id string) (*Blob, error) {
	var out Blob
	return &out, c.do(ctx, "GET", "/v1/inbox/"+url.PathEscape(id), nil, true, nil, &out)
}

func (c *Client) DeleteMessage(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/v1/inbox/"+url.PathEscape(id), nil, true, nil, nil)
}

func (c *Client) RetractMessage(ctx context.Context, id, token string) error {
	return c.do(ctx, "DELETE", "/v1/inbox/"+url.PathEscape(id), nil, false, map[string]string{"X-Delete-Token": token}, nil)
}
