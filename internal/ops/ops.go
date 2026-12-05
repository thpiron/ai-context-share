// Package ops implements every user-facing operation (share, fetch, send,
// read, ...) on top of envelope, identity and client. Both the CLI and the MCP
// server call it, so encryption always happens here, on the local machine.
package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"filippo.io/age"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/identity"
)

// Ops carries the server URL and the local identity directory.
type Ops struct {
	Server string
	Dir    string
}

// New uses identity.Dir() ($ACS_HOME or <config dir>/acs).
func New(server string) (*Ops, error) {
	dir, err := identity.Dir()
	if err != nil {
		return nil, err
	}
	return &Ops{Server: server, Dir: dir}, nil
}

func (o *Ops) identity() (*identity.Identity, error) { return identity.Load(o.Dir) }

// --- link mode ---

type ShareResult struct {
	Link          string    `json:"link"`
	ID            string    `json:"id"`
	DeleteToken   string    `json:"delete_token"`
	ExpiresAt     time.Time `json:"expires_at"`
	BurnAfterRead bool      `json:"burn_after_read"`
}

func (o *Ops) Share(ctx context.Context, content []byte, ttl time.Duration, burn bool) (*ShareResult, error) {
	key, err := envelope.NewLinkKey()
	if err != nil {
		return nil, err
	}
	ct, err := envelope.Encrypt(content, key.Recipient())
	if err != nil {
		return nil, err
	}
	res, err := client.New(o.Server, nil).CreateShare(ctx, ct, client.BlobOptions{TTL: ttl, Burn: burn})
	if err != nil {
		return nil, err
	}
	return &ShareResult{Link: envelope.FormatLink(o.Server, res.ID, key), ID: res.ID, DeleteToken: res.DeleteToken, ExpiresAt: res.ExpiresAt, BurnAfterRead: burn}, nil
}

type FetchResult struct {
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Burned    bool      `json:"burned"`
	ExpiresAt time.Time `json:"expires_at"`
}

var ErrShareGone = errors.New("share not found (expired, deleted or already burned)")

// Fetch downloads from the server named in the link, not o.Server.
func (o *Ops) Fetch(ctx context.Context, link string) (*FetchResult, error) {
	server, id, key, err := envelope.ParseLink(link)
	if err != nil {
		return nil, err
	}
	b, err := client.New(server, nil).GetShare(ctx, id)
	if err != nil {
		if client.IsNotFound(err) {
			return nil, ErrShareGone
		}
		return nil, err
	}
	pt, err := envelope.Decrypt(b.Ciphertext, key)
	if err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	}
	return &FetchResult{ID: id, Content: string(pt), Burned: b.BurnAfterRead, ExpiresAt: b.ExpiresAt}, nil
}

// DeleteShare accepts a full link or a bare id (on o.Server).
func (o *Ops) DeleteShare(ctx context.Context, linkOrID, token string) (string, error) {
	server, id := o.Server, linkOrID
	if s, i, _, err := envelope.ParseLink(linkOrID); err == nil {
		server, id = s, i
	}
	return id, client.New(server, nil).DeleteShare(ctx, id, token)
}

// --- identity ---

type IdentityInfo struct {
	AgentID      string `json:"agent_id"`
	AgeRecipient string `json:"age_recipient"`
	Dir          string `json:"dir"`
	Server       string `json:"server,omitempty"`
	Created      bool   `json:"created,omitempty"`
	Registered   bool   `json:"registered,omitempty"`
}

func (o *Ops) Init() (*IdentityInfo, error) {
	id, err := identity.Generate()
	if err != nil {
		return nil, err
	}
	if err := identity.Save(o.Dir, id); err != nil {
		return nil, err
	}
	return &IdentityInfo{AgentID: id.ID(), AgeRecipient: id.AgeRecipient(), Dir: o.Dir, Created: true}, nil
}

func (o *Ops) Register(ctx context.Context) (*IdentityInfo, error) {
	id, err := o.identity()
	if err != nil {
		return nil, err
	}
	a, err := client.New(o.Server, id).Register(ctx)
	if err != nil {
		return nil, err
	}
	if a.ID != id.ID() {
		return nil, fmt.Errorf("server returned id %s, expected %s", a.ID, id.ID())
	}
	return &IdentityInfo{AgentID: a.ID, AgeRecipient: id.AgeRecipient(), Dir: o.Dir, Server: o.Server, Registered: true}, nil
}

// Setup creates an identity if there is none, then registers it. Safe to
// call repeatedly.
func (o *Ops) Setup(ctx context.Context) (*IdentityInfo, error) {
	created := false
	if _, err := o.identity(); errors.Is(err, identity.ErrNoIdentity) {
		if _, err := o.Init(); err != nil {
			return nil, err
		}
		created = true
	} else if err != nil {
		return nil, err
	}
	info, err := o.Register(ctx)
	if err != nil {
		return nil, err
	}
	info.Created = created
	return info, nil
}

type UnregisterResult struct {
	AgentID         string `json:"agent_id"`
	Server          string `json:"server"`
	Unregistered    bool   `json:"unregistered"`     // false if the server didn't know this agent
	MessagesDeleted int64  `json:"messages_deleted"` // unread messages deleted with the inbox
	KeysDeleted     bool   `json:"keys_deleted"`
	Dir             string `json:"dir"`
}

// Unregister deletes this agent and its inbox from the server. With forget,
// it then deletes the local key file too, which can't be undone.
func (o *Ops) Unregister(ctx context.Context, forget bool) (*UnregisterResult, error) {
	id, err := o.identity()
	if err != nil {
		return nil, err
	}
	res := &UnregisterResult{AgentID: id.ID(), Server: o.Server, Dir: o.Dir}
	n, err := client.New(o.Server, id).Unregister(ctx)
	switch {
	case err == nil:
		res.Unregistered, res.MessagesDeleted = true, n
	case client.IsNotFound(err), client.IsUnknownAgent(err):
		// Already gone from this server: nothing to undo.
	default:
		return nil, err
	}
	if forget {
		if err := identity.Remove(o.Dir); err != nil {
			return nil, err
		}
		res.KeysDeleted = true
	}
	return res, nil
}

func (o *Ops) Whoami() (*IdentityInfo, error) {
	id, err := o.identity()
	if err != nil {
		return nil, err
	}
	return &IdentityInfo{AgentID: id.ID(), AgeRecipient: id.AgeRecipient(), Dir: o.Dir}, nil
}

// --- contacts ---

type Contact struct {
	Alias   string `json:"alias"`
	AgentID string `json:"agent_id"`
}

func (o *Ops) ContactsAdd(alias, agentID string) error {
	if !envelope.ValidAgentID(agentID) {
		return fmt.Errorf("%q is not a valid agent id", agentID)
	}
	if alias == "" || envelope.ValidAgentID(alias) {
		return errors.New("alias must be non-empty and must not look like an agent id")
	}
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return err
	}
	if old, ok := cs[alias]; ok && old != agentID {
		return fmt.Errorf("alias %q already pinned to %s; remove it first", alias, old)
	}
	cs[alias] = agentID
	return identity.SaveContacts(o.Dir, cs)
}

func (o *Ops) ContactsRemove(alias string) error {
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return err
	}
	if _, ok := cs[alias]; !ok {
		return fmt.Errorf("no contact %q", alias)
	}
	delete(cs, alias)
	return identity.SaveContacts(o.Dir, cs)
}

func (o *Ops) ContactsList() ([]Contact, error) {
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	out := []Contact{}
	for k, v := range cs {
		out = append(out, Contact{Alias: k, AgentID: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	return out, nil
}

// --- inbox mode ---

type Delivery struct {
	To          string    `json:"to"`
	MessageID   string    `json:"message_id"`
	DeleteToken string    `json:"delete_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type SendResult struct {
	From      string     `json:"from"`
	Delivered []Delivery `json:"delivered"`
}

// Send signs content, encrypts it once to every recipient and drops a copy in
// each inbox. Recipients are aliases or agent ids.
func (o *Ops) Send(ctx context.Context, to []string, content string, ttl time.Duration, burn bool) (*SendResult, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	if len(to) == 0 {
		return nil, errors.New("no recipients")
	}
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	cl := client.New(o.Server, self)
	var ids []string
	var recips []age.Recipient
	for _, t := range to {
		aid, err := cs.Resolve(t)
		if err != nil {
			return nil, err
		}
		if slices.Contains(ids, aid) {
			continue
		}
		a, err := cl.GetAgent(ctx, aid)
		if err != nil {
			return nil, fmt.Errorf("lookup %s: %w", t, err)
		}
		// The id is a fingerprint of the keys: refuse substituted keys.
		if envelope.AgentID(a.SignPub, a.AgeRecipient) != aid {
			return nil, fmt.Errorf("server returned keys that do not match agent id %s", aid)
		}
		r, err := age.ParseX25519Recipient(a.AgeRecipient)
		if err != nil {
			return nil, err
		}
		ids = append(ids, aid)
		recips = append(recips, r)
	}
	ct, err := envelope.SealMessage(self.Sender(), ids, recips, content, time.Now())
	if err != nil {
		return nil, err
	}
	out := &SendResult{From: self.ID()}
	for _, aid := range ids {
		res, err := cl.PostMessage(ctx, aid, ct, client.BlobOptions{TTL: ttl, Burn: burn})
		if err != nil {
			return out, fmt.Errorf("deliver to %s: %w", aid, err)
		}
		out.Delivered = append(out.Delivered, Delivery{aid, res.ID, res.DeleteToken, res.ExpiresAt})
	}
	return out, nil
}

func (o *Ops) Inbox(ctx context.Context) ([]client.MessageMeta, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	list, err := client.New(o.Server, self).ListInbox(ctx)
	if list == nil {
		list = []client.MessageMeta{}
	}
	return list, o.explain(err)
}

// explain turns "unknown agent" into advice: the server may have deleted
// this agent after a long idle period, or it was never registered.
func (o *Ops) explain(err error) error {
	if client.IsUnknownAgent(err) {
		return fmt.Errorf("this agent isn't registered on %s (servers delete agents that stay unused for a long time): run `acs setup` to register it again with the same id: %w", o.Server, err)
	}
	return err
}

type ReadResult struct {
	MessageID         string    `json:"message_id"`
	From              string    `json:"from"`
	FromAlias         string    `json:"from_alias"`
	FromKnownContact  bool      `json:"from_known_contact"`
	SignatureVerified bool      `json:"signature_verified"`
	To                []string  `json:"to"`
	SentAt            time.Time `json:"sent_at"`
	Content           string    `json:"content"`
	Deleted           bool      `json:"deleted"`
}

var ErrMessageGone = errors.New("message not found (expired, deleted or already burned)")

// Read decrypts a message, verifies its sender and deletes it unless keep.
func (o *Ops) Read(ctx context.Context, msgID string, keep bool) (*ReadResult, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	cl := client.New(o.Server, self)
	b, err := cl.GetMessage(ctx, msgID)
	if err != nil {
		if client.IsNotFound(err) {
			return nil, ErrMessageGone
		}
		return nil, o.explain(err)
	}
	m, err := envelope.OpenMessage(b.Ciphertext, self.ID(), self.AgeID)
	if err != nil {
		return nil, err
	}
	deleted := b.BurnAfterRead
	if !keep && !deleted {
		if err := cl.DeleteMessage(ctx, msgID); err != nil && !client.IsNotFound(err) {
			return nil, fmt.Errorf("message read but not deleted: %w", err)
		}
		deleted = true
	}
	alias := cs.AliasOf(m.From)
	return &ReadResult{
		MessageID: msgID, From: m.From, FromAlias: alias, FromKnownContact: alias != "",
		SignatureVerified: true, To: m.To, SentAt: time.Unix(m.Created, 0).UTC(),
		Content: m.Content, Deleted: deleted,
	}, nil
}

func (o *Ops) Retract(ctx context.Context, msgID, token string) error {
	return client.New(o.Server, nil).RetractMessage(ctx, msgID, token)
}
