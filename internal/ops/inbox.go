package ops

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/identity"
)

type Delivery struct {
	To          string    `json:"to"`
	MessageID   string    `json:"message_id"` // the server's id in that inbox, for retract
	DeleteToken string    `json:"delete_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type SendResult struct {
	ID        string     `json:"id"`     // the message id, the same for every recipient
	Thread    string     `json:"thread"` // wait on it for replies
	From      string     `json:"from"`
	Delivered []Delivery `json:"delivered"`
}

// SendOptions are the optional parts of a message.
type SendOptions struct {
	TTL       time.Duration
	Subject   string
	Thread    string
	InReplyTo string
}

// Send signs content, encrypts it once to every recipient and drops a copy in
// each inbox. Recipients are aliases or agent ids.
func (o *Ops) Send(ctx context.Context, to []string, c Content, opt SendOptions) (*SendResult, error) {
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
			if client.IsNotFound(err) {
				return nil, fmt.Errorf("%s isn't registered on %s: it must run `acs setup` first", t, o.Server)
			}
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
	meta := envelope.MessageMeta{Name: self.Name, Subject: opt.Subject, Thread: opt.Thread, InReplyTo: opt.InReplyTo,
		ContentType: c.ContentType, Filename: c.Filename}
	m, ct, err := envelope.SealMessage(self.Sender(), ids, recips, c.Data, meta, o.clock())
	if err != nil {
		return nil, err
	}
	// Answers in this thread are listed even from senders who aren't contacts.
	if err := identity.RecordThread(o.Dir, m.Thread, o.clock()); err != nil {
		return nil, err
	}
	out := &SendResult{ID: m.ID, Thread: m.Thread, From: self.ID()}
	for _, aid := range ids {
		res, err := cl.PostMessage(ctx, aid, ct, client.BlobOptions{TTL: opt.TTL})
		if err != nil {
			return out, fmt.Errorf("deliver to %s: %w", aid, err)
		}
		out.Delivered = append(out.Delivered, Delivery{aid, res.ID, res.DeleteToken, res.ExpiresAt})
	}
	return out, nil
}

// Reply answers a message, in its thread. ref is the inbox message id, or
// the message id, of a message read here (or still in the inbox). The reply
// goes to its sender, and with all, to its other recipients too.
func (o *Ops) Reply(ctx context.Context, ref string, all bool, c Content, opt SendOptions) (*SendResult, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	orig, err := identity.FindReceived(o.Dir, ref)
	if errors.Is(err, identity.ErrNotReceived) {
		// Not read yet: it may still be in the inbox.
		item, perr := o.peek(ctx, client.New(o.Server, self), self, ref)
		if perr != nil || !item.Valid {
			return nil, err
		}
		orig = &identity.Received{ID: item.MessageID, Thread: item.Thread, From: item.From, To: item.To, Subject: item.Subject}
	} else if err != nil {
		return nil, err
	}
	to := []string{orig.From}
	if all {
		for _, t := range orig.To {
			if t != self.ID() && t != orig.From {
				to = append(to, t)
			}
		}
	}
	opt.Thread, opt.InReplyTo = orig.Thread, orig.ID
	if opt.Subject == "" && orig.Subject != "" {
		opt.Subject = orig.Subject
		if !strings.HasPrefix(strings.ToLower(opt.Subject), "re:") {
			opt.Subject = "Re: " + opt.Subject
		}
		for len(opt.Subject) > envelope.MaxSubject {
			_, n := lastRune(opt.Subject)
			opt.Subject = opt.Subject[:len(opt.Subject)-n]
		}
	}
	return o.Send(ctx, to, c, opt)
}

func lastRune(s string) (rune, int) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i]&0xc0 != 0x80 {
			return rune(s[i]), len(s) - i
		}
	}
	return 0, 1
}

// Sender says who sent a message. From is verified by signature; FromName is
// only what the sender claims.
type Sender struct {
	From             string `json:"from"`
	FromAlias        string `json:"from_alias"` // set only if the sender is a contact
	FromKnownContact bool   `json:"from_known_contact"`
	FromName         string `json:"from_name,omitempty"` // self-declared, unverified
	FromSelf         bool   `json:"from_self,omitempty"` // sent by this agent itself
}

// Label is how to show a sender: a contact's alias wins, and a self-declared
// name is never shown as if it were verified.
func (s Sender) Label() string {
	switch {
	case s.FromSelf:
		return "you (" + s.From + ")"
	case s.FromAlias != "":
		return s.FromAlias + " (" + s.From + ")"
	case s.FromName != "":
		return fmt.Sprintf("%q (unverified name, not a contact) %s", s.FromName, s.From)
	}
	return s.From + " (not a contact)"
}

func sender(m *envelope.Message, cs identity.Contacts, self string) Sender {
	alias := cs.AliasOf(m.From)
	return Sender{From: m.From, FromAlias: alias, FromKnownContact: alias != "", FromName: m.FromName, FromSelf: m.From == self}
}

// InboxItem is a waiting message, decrypted to show what it is. Invalid
// messages (bad signature, not addressed to us, ...) have Valid false and an
// Error; delete them with Discard.
type InboxItem struct {
	ID        string    `json:"id"` // the server's id: pass it to read, reply or discard
	Size      int       `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Valid     bool      `json:"valid"`
	Error     string    `json:"error,omitempty"`

	MessageID string `json:"message_id,omitempty"` // the sender's id
	Thread    string `json:"thread,omitempty"`
	InReplyTo string `json:"in_reply_to,omitempty"`
	Sender
	To          []string `json:"to,omitempty"`
	SentAt      int64    `json:"-"`
	Subject     string   `json:"subject,omitempty"`
	ContentType string   `json:"content_type,omitempty"`
	Filename    string   `json:"filename,omitempty"`
	IsText      bool     `json:"is_text"`
	// Withheld is set by Redacted: the sender's own text isn't shown.
	Withheld bool `json:"withheld,omitempty"`
}

// WithheldNote explains Withheld to agents.
const WithheldNote = "This sender isn't a contact, so the text it wrote (subject, name, file name, exact type) is withheld from this list. Read the message only if the user asks to."

// Redacted returns the item as an agent should first see it. For a sender
// who is neither a contact nor this agent, anyone can write anything, so the
// text the sender wrote (subject, name, file name, the exact content type)
// stays out of the list until someone chooses to read the message. A list of
// the inbox then can't carry a prompt injection from a stranger.
func (it InboxItem) Redacted() InboxItem {
	if !it.Valid || it.FromAlias != "" || it.FromSelf {
		return it
	}
	it.Subject, it.FromName, it.Filename = "", "", ""
	it.ContentType = "application/octet-stream"
	if it.IsText {
		it.ContentType = "text/plain"
	}
	it.Withheld = true
	return it
}

// Redacted applies InboxItem.Redacted to every message.
func (r *InboxResult) Redacted() *InboxResult {
	out := *r
	out.Messages = make([]InboxItem, len(r.Messages))
	for i, m := range r.Messages {
		out.Messages[i] = m.Redacted()
	}
	return &out
}

type InboxResult struct {
	Messages []InboxItem `json:"messages"`
	More     int         `json:"more"` // waiting messages not decrypted (past the limit)
	// Hidden counts messages left out because they come from senders who
	// aren't contacts, outside threads this agent took part in, or failed
	// verification. They stay on the server; list them with All.
	Hidden int `json:"hidden,omitempty"`
	// Discarded counts messages from blocked senders, deleted unread.
	Discarded int  `json:"discarded,omitempty"`
	TimedOut  bool `json:"timed_out,omitempty"`
}

// HiddenNote explains Hidden to agents.
const HiddenNote = "Some messages are hidden: they come from senders who aren't contacts, outside conversations this agent took part in, or failed verification. Tell the user how many; list them only if the user asks."

// inboxFilter decides which decrypted messages are listed.
type inboxFilter struct {
	all     bool
	self    string
	blocked identity.Blocked
	threads map[string]bool
}

func (o *Ops) inboxFilter(self string, all bool) (*inboxFilter, error) {
	bl, err := identity.LoadBlocked(o.Dir)
	if err != nil {
		return nil, err
	}
	ts, err := identity.KnownThreads(o.Dir, o.clock())
	if err != nil {
		return nil, err
	}
	return &inboxFilter{all: all, self: self, blocked: bl, threads: ts}, nil
}

// blocks says whether a message comes from a blocked sender.
func (f *inboxFilter) blocks(it *InboxItem) bool { return it.Valid && f.blocked.Has(it.From) }

// trusted says whether a message is listed by default: valid, and from a
// contact, from this agent, or in a thread this agent took part in. Anyone
// can write to any inbox, so the rest is hidden until the user asks.
func (f *inboxFilter) trusted(it *InboxItem) bool {
	return it.Valid && (it.FromAlias != "" || it.FromSelf || f.threads[it.Thread])
}

// sift discards messages from blocked senders and, unless f.all, leaves out
// untrusted ones, counting both in res.
func (o *Ops) sift(ctx context.Context, cl *client.Client, f *inboxFilter, items []InboxItem, res *InboxResult) error {
	for _, it := range items {
		switch {
		case f.blocks(&it):
			if err := cl.DeleteMessage(ctx, it.ID); err != nil && !client.IsNotFound(err) {
				return fmt.Errorf("discard a message from blocked sender %s: %w", it.From, err)
			}
			res.Discarded++
		case f.all || f.trusted(&it):
			res.Messages = append(res.Messages, it)
		default:
			res.Hidden++
		}
	}
	return nil
}

// peek fetches and decrypts one message without deleting it.
func (o *Ops) peek(ctx context.Context, cl *client.Client, self *identity.Identity, id string) (*InboxItem, error) {
	b, err := cl.GetMessage(ctx, id)
	if err != nil {
		if client.IsNotFound(err) {
			return nil, ErrMessageGone
		}
		return nil, o.explain(err)
	}
	item := &InboxItem{ID: id, Size: len(b.Ciphertext), CreatedAt: b.CreatedAt, ExpiresAt: b.ExpiresAt}
	m, err := envelope.OpenMessage(b.Ciphertext, self.ID(), self.AgeID)
	if err != nil {
		item.Error = strings.TrimPrefix(err.Error(), "envelope: ")
		return item, nil
	}
	cs, err := identity.LoadContacts(o.Dir)
	if err != nil {
		return nil, err
	}
	item.Valid = true
	item.MessageID, item.Thread, item.InReplyTo = m.ID, m.Thread, m.InReplyTo
	item.Sender, item.To, item.SentAt = sender(m, cs, self.ID()), m.To, m.Created
	item.Subject, item.ContentType, item.Filename = m.Subject, m.ContentType, m.Filename
	item.IsText = envelope.IsTextType(m.ContentType)
	return item, nil
}

// peekAll decrypts messages, four at a time, keeping their order. Messages
// deleted meanwhile are left out.
func (o *Ops) peekAll(ctx context.Context, cl *client.Client, self *identity.Identity, metas []client.MessageMeta) ([]InboxItem, error) {
	items := make([]*InboxItem, len(metas))
	errs := make([]error, len(metas))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, m := range metas {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			items[i], errs[i] = o.peek(ctx, cl, self, m.ID)
		})
	}
	wg.Wait()
	out := []InboxItem{}
	for i := range items {
		switch {
		case errors.Is(errs[i], ErrMessageGone):
		case errs[i] != nil:
			return nil, errs[i]
		default:
			out = append(out, *items[i])
		}
	}
	return out, nil
}

// Inbox lists waiting messages, oldest first, decrypting up to limit of them
// to show their sender and subject. Only messages from contacts, from this
// agent, or in threads it took part in are listed, unless all; the others are
// counted in Hidden. Messages from blocked senders are deleted; nothing else
// is.
func (o *Ops) Inbox(ctx context.Context, limit int, all bool) (*InboxResult, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	f, err := o.inboxFilter(self.ID(), all)
	if err != nil {
		return nil, err
	}
	cl := client.New(o.Server, self)
	metas, err := cl.ListInbox(ctx)
	if err != nil {
		return nil, o.explain(err)
	}
	res := &InboxResult{Messages: []InboxItem{}}
	if limit > 0 && len(metas) > limit {
		res.More = len(metas) - limit
		metas = metas[:limit]
	}
	items, err := o.peekAll(ctx, cl, self, metas)
	if err != nil {
		return nil, err
	}
	if err := o.sift(ctx, cl, f, items, res); err != nil {
		return nil, err
	}
	return res, nil
}

// WaitFilter selects the messages Wait returns. Thread and From are explicit
// choices, so they match any sender. Without them, Wait returns the messages
// Inbox lists: from contacts, this agent, or known threads, or with All any
// message, valid or not.
type WaitFilter struct {
	Thread string
	From   string // alias or agent id
	All    bool
}

// PollInterval is how often Wait checks the inbox.
var PollInterval = 3 * time.Second

// Wait returns the waiting messages that match f, as soon as there is at
// least one, including messages already waiting when it starts. After
// timeout it returns an empty result with TimedOut set.
func (o *Ops) Wait(ctx context.Context, f WaitFilter, timeout time.Duration) (*InboxResult, error) {
	self, err := o.identity()
	if err != nil {
		return nil, err
	}
	if f.From != "" {
		cs, err := identity.LoadContacts(o.Dir)
		if err != nil {
			return nil, err
		}
		if f.From, err = cs.Resolve(f.From); err != nil {
			return nil, err
		}
	}
	if f.Thread != "" && !envelope.ValidAgentID(f.Thread) {
		return nil, fmt.Errorf("%q is not a thread id", f.Thread)
	}
	filter, err := o.inboxFilter(self.ID(), f.All)
	if err != nil {
		return nil, err
	}
	match := func(it *InboxItem) bool {
		if f.Thread == "" && f.From == "" {
			return f.All || filter.trusted(it)
		}
		return it.Valid && (f.Thread == "" || it.Thread == f.Thread) && (f.From == "" || it.From == f.From)
	}
	cl := client.New(o.Server, self)
	discarded := 0
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	seen := map[string]*InboxItem{} // decrypted once, by server id
	for {
		metas, err := cl.ListInbox(ctx)
		if err != nil {
			return nil, o.explain(err)
		}
		var fresh []client.MessageMeta
		for _, m := range metas {
			if _, ok := seen[m.ID]; !ok {
				fresh = append(fresh, m)
			}
		}
		items, err := o.peekAll(ctx, cl, self, fresh)
		if err != nil {
			return nil, err
		}
		for i := range items {
			if filter.blocks(&items[i]) {
				if err := cl.DeleteMessage(ctx, items[i].ID); err != nil && !client.IsNotFound(err) {
					return nil, fmt.Errorf("discard a message from blocked sender %s: %w", items[i].From, err)
				}
				discarded++
				continue
			}
			seen[items[i].ID] = &items[i]
		}
		res := &InboxResult{Messages: []InboxItem{}, Discarded: discarded}
		for _, m := range metas {
			it, ok := seen[m.ID]
			switch {
			case !ok:
			case match(it):
				res.Messages = append(res.Messages, *it)
			case !f.All && !filter.trusted(it):
				res.Hidden++
			}
		}
		if len(res.Messages) > 0 {
			return res, nil
		}
		jitter := time.Duration(rand.Int64N(int64(PollInterval / 3)))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			res.TimedOut = true
			return res, nil
		case <-time.After(PollInterval + jitter):
		}
	}
}

type ReadResult struct {
	ID        string `json:"id"`         // the server's id
	MessageID string `json:"message_id"` // the sender's id
	Thread    string `json:"thread"`
	InReplyTo string `json:"in_reply_to,omitempty"`
	Sender
	SignatureVerified bool      `json:"signature_verified"`
	To                []string  `json:"to"`
	SentAt            time.Time `json:"sent_at"`
	Subject           string    `json:"subject,omitempty"`
	Received
	Deleted bool `json:"deleted"`
}

var ErrMessageGone = errors.New("message not found (expired, deleted or already read)")

// ReadOptions say when a read message stays on the server.
type ReadOptions struct {
	Keep bool // never delete it
	// KeepBinary keeps a message that isn't text: the caller can't show it
	// and has nowhere to save it, so deleting it would lose it.
	KeepBinary bool
}

// Read decrypts a message, verifies its sender and deletes it (see
// ReadOptions). It remembers the message's metadata, never its content, for
// Reply.
func (o *Ops) Read(ctx context.Context, msgID string, opt ReadOptions) (*ReadResult, error) {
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
		return nil, fmt.Errorf("%w (delete it with `acs discard %s`)", err, msgID)
	}
	now := o.clock()
	// Reading a message joins its thread: later messages in it are listed.
	if err := identity.RecordThread(o.Dir, m.Thread, now); err != nil {
		return nil, err
	}
	if err := identity.RecordReceived(o.Dir, identity.Received{ServerID: msgID, ID: m.ID, Thread: m.Thread, From: m.From,
		FromName: m.FromName, To: m.To, Subject: m.Subject, Server: o.Server, ReceivedAt: now}, now); err != nil {
		return nil, err
	}
	deleted := false
	if !opt.Keep && !(opt.KeepBinary && !m.Payload().IsText()) {
		if err := cl.DeleteMessage(ctx, msgID); err != nil && !client.IsNotFound(err) {
			return nil, fmt.Errorf("message read but not deleted: %w", err)
		}
		deleted = true
	}
	return &ReadResult{
		ID: msgID, MessageID: m.ID, Thread: m.Thread, InReplyTo: m.InReplyTo,
		Sender: sender(m, cs, self.ID()), SignatureVerified: true, To: m.To, SentAt: time.Unix(m.Created, 0).UTC(),
		Subject: m.Subject, Received: received(m.Payload()), Deleted: deleted,
	}, nil
}

// Discard deletes a message from this agent's inbox without reading it.
func (o *Ops) Discard(ctx context.Context, msgID string) error {
	self, err := o.identity()
	if err != nil {
		return err
	}
	err = client.New(o.Server, self).DeleteMessage(ctx, msgID)
	if client.IsNotFound(err) {
		return ErrMessageGone
	}
	return o.explain(err)
}

func (o *Ops) Retract(ctx context.Context, msgID, token string) error {
	return client.New(o.Server, nil).RetractMessage(ctx, msgID, token)
}
