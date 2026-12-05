// Package ops implements every user-facing operation (share, fetch, send,
// read, ...) on top of envelope, identity and client. Both the CLI and the MCP
// server call it, so encryption always happens here, on the local machine.
package ops

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/identity"
)

// Ops carries the server URL and the local identity directory.
type Ops struct {
	Server       string
	ServerSource string // flag, ACS_SERVER, config, or "" when no server is set
	Dir          string
	now          func() time.Time
}

// New uses identity.Dir() ($ACS_HOME or <config dir>/acs). The server is, in
// order: server (the --server flag), $ACS_SERVER, or the one saved in
// config.json. It may stay empty: operations that need it then fail with
// client.ErrNoServer, which says how to set one.
func New(server string) (*Ops, error) {
	dir, err := identity.Dir()
	if err != nil {
		return nil, err
	}
	o := &Ops{Dir: dir, now: time.Now}
	switch {
	case server != "":
		o.Server, o.ServerSource = server, "flag"
	case os.Getenv("ACS_SERVER") != "":
		o.Server, o.ServerSource = os.Getenv("ACS_SERVER"), "ACS_SERVER"
	default:
		c, err := identity.LoadConfig(dir)
		if err != nil {
			return nil, err
		}
		if c.Server != "" {
			o.Server, o.ServerSource = c.Server, "config"
		}
	}
	o.Server = strings.TrimRight(o.Server, "/")
	return o, nil
}

// SetServer saves the server in config.json, for every later command. It
// doesn't change $ACS_SERVER, which still wins if set.
func (o *Ops) SetServer(server string) (string, error) {
	s, err := identity.NormalizeServer(server)
	if err != nil {
		return "", err
	}
	c, err := identity.LoadConfig(o.Dir)
	if err != nil {
		return "", err
	}
	c.Server = s
	if err := identity.SaveConfig(o.Dir, c); err != nil {
		return "", err
	}
	if o.ServerSource != "flag" && o.ServerSource != "ACS_SERVER" {
		o.Server, o.ServerSource = s, "config"
	}
	return s, nil
}

func (o *Ops) identity() (*identity.Identity, error) { return identity.Load(o.Dir) }

func (o *Ops) clock() time.Time {
	if o.now == nil {
		return time.Now()
	}
	return o.now()
}

// --- link mode ---

type ShareResult struct {
	Link          string    `json:"link"`
	ID            string    `json:"id"`
	DeleteToken   string    `json:"delete_token"`
	ExpiresAt     time.Time `json:"expires_at"`
	BurnAfterRead bool      `json:"burn_after_read"`
	ContentType   string    `json:"content_type"`
	Filename      string    `json:"filename,omitempty"`
	Size          int       `json:"size"`
}

func (o *Ops) Share(ctx context.Context, c Content, ttl time.Duration, burn bool) (*ShareResult, error) {
	key, err := envelope.NewLinkKey()
	if err != nil {
		return nil, err
	}
	ct, err := envelope.SealPayload(c.payload(), key.Recipient())
	if err != nil {
		return nil, err
	}
	res, err := client.New(o.Server, nil).CreateShare(ctx, ct, client.BlobOptions{TTL: ttl, Burn: burn})
	if err != nil {
		return nil, err
	}
	return &ShareResult{Link: envelope.FormatLink(o.Server, res.ID, key), ID: res.ID, DeleteToken: res.DeleteToken,
		ExpiresAt: res.ExpiresAt, BurnAfterRead: burn, ContentType: c.ContentType, Filename: c.Filename, Size: len(c.Data)}, nil
}

type FetchResult struct {
	ID string `json:"id"`
	Received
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
	p, err := envelope.OpenPayload(b.Ciphertext, key)
	if err != nil {
		return nil, err
	}
	return &FetchResult{ID: id, Received: received(p), Burned: b.BurnAfterRead, ExpiresAt: b.ExpiresAt}, nil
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
	Name         string `json:"name,omitempty"`
	Card         string `json:"card,omitempty"`
	AgeRecipient string `json:"age_recipient"`
	Dir          string `json:"dir"`
	Server       string `json:"server,omitempty"`
	Created      bool   `json:"created,omitempty"`
	Registered   bool   `json:"registered,omitempty"`
}

func (o *Ops) info(id *identity.Identity) *IdentityInfo {
	card := ""
	if o.Server != "" {
		card = identity.FormatCard(o.Server, id.ID(), id.Name)
	}
	return &IdentityInfo{AgentID: id.ID(), Name: id.Name, Card: card, AgeRecipient: id.AgeRecipient(), Dir: o.Dir}
}

// Init creates an identity, with an optional name.
func (o *Ops) Init(name string) (*IdentityInfo, error) {
	if err := identity.CheckName(name); err != nil {
		return nil, err
	}
	id, err := identity.Generate()
	if err != nil {
		return nil, err
	}
	id.Name = name
	if err := identity.Save(o.Dir, id); err != nil {
		return nil, err
	}
	info := o.info(id)
	info.Created = true
	return info, nil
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
	info := o.info(id)
	info.Server, info.Registered = o.Server, true
	return info, nil
}

// Setup creates an identity if there is none, sets its name if name isn't
// empty, then registers it. Safe to call repeatedly.
func (o *Ops) Setup(ctx context.Context, name string) (*IdentityInfo, error) {
	if o.Server == "" {
		return nil, client.ErrNoServer
	}
	created := false
	if _, err := o.identity(); errors.Is(err, identity.ErrNoIdentity) {
		if _, err := o.Init(name); err != nil {
			return nil, err
		}
		created = true
	} else if err != nil {
		return nil, err
	} else if name != "" {
		if _, err := identity.SetName(o.Dir, name); err != nil {
			return nil, err
		}
	}
	info, err := o.Register(ctx)
	if err != nil {
		return nil, err
	}
	info.Created = created
	// A server given with --server for the first setup is the one to keep.
	if o.ServerSource == "flag" {
		if c, err := identity.LoadConfig(o.Dir); err == nil && c.Server == "" {
			if _, err := o.SetServer(o.Server); err != nil {
				return nil, err
			}
		}
	}
	return info, nil
}

// SetName changes the name declared in the messages this agent sends. It is
// local: nothing is sent to the server.
func (o *Ops) SetName(name string) (*IdentityInfo, error) {
	id, err := identity.SetName(o.Dir, name)
	if err != nil {
		return nil, err
	}
	return o.info(id), nil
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
	return o.info(id), nil
}

// ExportIdentity returns the identity and contacts, encrypted with passphrase.
func (o *Ops) ExportIdentity(passphrase []byte) ([]byte, error) {
	return identity.Export(o.Dir, passphrase)
}

type ImportResult struct {
	IdentityInfo
	ContactsAdded int `json:"contacts_added"`
}

// ImportIdentity restores an export made by ExportIdentity.
func (o *Ops) ImportIdentity(data, passphrase []byte, force bool) (*ImportResult, error) {
	res, err := identity.Import(o.Dir, data, passphrase, force)
	if err != nil {
		return nil, err
	}
	return &ImportResult{IdentityInfo: *o.info(res.Identity), ContactsAdded: res.ContactsAdded}, nil
}

// --- contacts ---

type Contact struct {
	Alias   string `json:"alias"`
	AgentID string `json:"agent_id"`
}

type ContactAdded struct {
	Contact
	Warnings []string `json:"warnings,omitempty"`
}

// ContactsAdd pins a contact. ref is a contact card or an agent id; alias may
// be empty for a card that carries a name. The agent's keys are looked up
// and checked against its id when the server knows it.
func (o *Ops) ContactsAdd(ctx context.Context, alias, ref string) (*ContactAdded, error) {
	server, agentID, name, err := identity.ParseCard(ref)
	if err != nil {
		return nil, err
	}
	if alias == "" {
		if alias = Slug(name); alias == "" {
			return nil, errors.New("give an alias for this contact, e.g. `acs contacts add bob <id>`")
		}
	}
	if envelope.ValidAgentID(alias) || alias != strings.TrimSpace(alias) || alias == "" {
		return nil, errors.New("alias must be non-empty, without surrounding spaces, and must not look like an agent id")
	}
	if err := envelope.CheckText("alias", alias, envelope.MaxName); err != nil {
		return nil, err
	}
	res := &ContactAdded{Contact: Contact{Alias: alias, AgentID: agentID}}
	if server != "" && !sameServer(server, o.Server) {
		res.Warnings = append(res.Warnings, fmt.Sprintf("this card is for %s, but acs uses %s: messages only reach agents on the same server", server, o.Server))
	}
	a, err := client.New(o.Server, nil).GetAgent(ctx, agentID)
	switch {
	case client.IsNotFound(err):
		res.Warnings = append(res.Warnings, "this agent isn't registered on "+o.Server+" yet: messages to it will fail until it runs `acs setup`")
	case err != nil:
		res.Warnings = append(res.Warnings, "couldn't check the agent on the server: "+err.Error())
	case envelope.AgentID(a.SignPub, a.AgeRecipient) != agentID:
		return nil, fmt.Errorf("server returned keys that do not match agent id %s", agentID)
	}
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	if old, ok := cs[alias]; ok && old != agentID {
		return nil, fmt.Errorf("alias %q already pinned to %s; remove it first", alias, old)
	}
	cs[alias] = agentID
	if err := identity.SaveContacts(o.Dir, cs); err != nil {
		return nil, err
	}
	// Adding a contact is a choice to hear from it: lift a block.
	if bl, err := identity.LoadBlocked(o.Dir); err != nil {
		return nil, err
	} else if bl.Has(agentID) {
		if err := o.Unblock(agentID); err != nil {
			return nil, err
		}
		res.Warnings = append(res.Warnings, "this agent was blocked: it isn't anymore")
	}
	return res, nil
}

func sameServer(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	return strings.EqualFold(ua.Host, ub.Host) && strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

// Slug turns a self-declared name into an alias: lower case letters, digits,
// "-" and "_". "Alice B." becomes "alice-b".
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '_':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.TrimRight(b.String(), "-")
	if len(s) > 32 {
		s = strings.TrimRight(s[:32], "-")
	}
	if envelope.ValidAgentID(s) {
		return ""
	}
	return s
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

// Blocked says what Block changed.
type Blocked struct {
	AgentID         string   `json:"agent_id"`
	ContactsRemoved []string `json:"contacts_removed,omitempty"` // aliases that pointed to it
}

// Block discards every message from an agent, now and later, unread. ref is
// an alias or an agent id; a contact is removed, since a blocked agent can't
// be one.
func (o *Ops) Block(ref string) (*Blocked, error) {
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	aid, err := cs.Resolve(ref)
	if err != nil {
		return nil, err
	}
	if self, err := identity.Load(o.Dir); err == nil && self.ID() == aid {
		return nil, errors.New("that's this agent's own id")
	}
	bl, err := identity.LoadBlocked(o.Dir)
	if err != nil {
		return nil, err
	}
	if err := identity.SaveBlocked(o.Dir, append(bl, aid)); err != nil {
		return nil, err
	}
	res := &Blocked{AgentID: aid}
	for alias, id := range cs {
		if id == aid {
			res.ContactsRemoved = append(res.ContactsRemoved, alias)
			delete(cs, alias)
		}
	}
	sort.Strings(res.ContactsRemoved)
	if len(res.ContactsRemoved) > 0 {
		return res, identity.SaveContacts(o.Dir, cs)
	}
	return res, nil
}

// Unblock lets an agent's messages through again.
func (o *Ops) Unblock(agentID string) error {
	bl, err := identity.LoadBlocked(o.Dir)
	if err != nil {
		return err
	}
	if !bl.Has(agentID) {
		return fmt.Errorf("%s isn't blocked", agentID)
	}
	return identity.SaveBlocked(o.Dir, slices.DeleteFunc(bl, func(id string) bool { return id == agentID }))
}

// BlockedList returns the blocked agent ids.
func (o *Ops) BlockedList() ([]string, error) {
	bl, err := identity.LoadBlocked(o.Dir)
	if bl == nil {
		bl = identity.Blocked{}
	}
	return bl, err
}

// explain turns "unknown agent" into advice: the server may have deleted
// this agent after a long idle period, or it was never registered.
func (o *Ops) explain(err error) error {
	if client.IsUnknownAgent(err) {
		return fmt.Errorf("this agent isn't registered on %s (servers delete agents that stay unused for a long time): run `acs setup` to register it again with the same id: %w", o.Server, err)
	}
	return err
}
