package ops

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/identity"
	"github.com/thpiron/ai-context-share/internal/version"
)

// Check statuses.
const (
	CheckOK   = "ok"
	CheckWarn = "warn" // works, but something is worth fixing
	CheckFail = "fail" // blocks sharing
	CheckInfo = "info" // not set up, and that's fine until needed
)

// Check is one item of the doctor's report. Detail and Fix are written for
// the user, in plain words.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

type DoctorReport struct {
	OK            bool    `json:"ok"`              // nothing failed
	CanShareLinks bool    `json:"can_share_links"` // link mode works
	CanUseInbox   bool    `json:"can_use_inbox"`   // inbox mode works
	Version       string  `json:"version"`
	Server        string  `json:"server,omitempty"`
	ServerSource  string  `json:"server_source,omitempty"`
	AgentID       string  `json:"agent_id,omitempty"`
	Card          string  `json:"card,omitempty"`
	Checks        []Check `json:"checks"`
}

func (r *DoctorReport) add(name, status, detail, fix string) {
	r.Checks = append(r.Checks, Check{name, status, detail, fix})
	if status == CheckFail {
		r.OK = false
	}
}

// Doctor checks everything acs needs and says how to fix what's missing.
// It never changes anything. checkPath also checks that agents find this acs
// on PATH, which matters for the CLI, not for an MCP server started by path.
func (o *Ops) Doctor(ctx context.Context, checkPath bool) *DoctorReport {
	r := &DoctorReport{OK: true, Version: version.Version, Server: o.Server, ServerSource: o.ServerSource}

	if checkPath {
		r.checkPath()
	}

	// Server.
	if o.Server == "" {
		r.add("server", CheckFail, "No server is set, so acs doesn't know where to send things.",
			"Run `acs server https://<your server>`. Ask whoever runs your ai-context-share server for its address.")
		r.addIdentity(o, false)
		return r
	}
	u, err := url.Parse(o.Server)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		r.add("server", CheckFail, fmt.Sprintf("The server address %q isn't a valid URL.", o.Server),
			"Run `acs server https://<your server>` with the right address.")
		r.addIdentity(o, false)
		return r
	}
	r.add("server", CheckOK, fmt.Sprintf("The server is %s (from %s).", o.Server, SourceText(o.ServerSource)), "")
	if u.Scheme == "http" && !isLocal(u.Hostname()) {
		r.add("https", CheckWarn, "The server address uses http, not https: links and messages travel unprotected by TLS.",
			"Use the https:// address of the server.")
	}

	// Reachable, and which version?
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client.Warn = func(string) {} // reported as a check instead
	sv, err := client.New(o.Server, nil).ServerVersion(cctx)
	reachable := err == nil
	switch {
	case err == nil:
		r.add("reachable", CheckOK, "The server answers"+map[bool]string{true: " (version " + sv + ").", false: "."}[sv != ""], "")
	default:
		r.add("reachable", CheckFail, "Can't reach the server: "+plainNetError(err), "Check the address, your internet connection or VPN, and that the server is running.")
	}
	if reachable {
		switch version.Check(version.Version, sv) {
		case version.ClientOlder, version.ServerOlder:
			r.add("version", CheckWarn, client.VersionWarning(version.Version, sv), "Install the version the message names.")
		}
		r.CanShareLinks = true
	}
	r.addIdentity(o, reachable)
	return r
}

// addIdentity checks the inbox-mode identity and its registration.
func (r *DoctorReport) addIdentity(o *Ops, reachable bool) {
	id, err := o.identity()
	switch {
	case errors.Is(err, identity.ErrNoIdentity):
		r.add("identity", CheckInfo, "No identity yet. You only need one to send messages to agents or receive them; links work without it.",
			"Run `acs setup --name <your name>` when you want an inbox.")
		return
	case err != nil:
		r.add("identity", CheckFail, "The identity file can't be read: "+err.Error(), "Restore it from a backup (`acs identity import`), or move it away and run `acs setup` to start a new identity.")
		return
	}
	r.AgentID = id.ID()
	r.Card = o.info(id).Card
	r.add("identity", CheckOK, "This agent's id is "+id.ID()+nameSuffix(id.Name)+".", "")
	if !reachable {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := client.New(o.Server, nil).GetAgent(ctx, id.ID())
	switch {
	case client.IsNotFound(err):
		r.add("registered", CheckWarn, "This agent isn't registered on the server, so nobody can send it messages. Servers forget agents unused for a long time.",
			"Run `acs setup`. It keeps the same id.")
	case err != nil:
		r.add("registered", CheckWarn, "Couldn't check the registration: "+plainNetError(err), "")
	case envelope.AgentID(a.SignPub, a.AgeRecipient) != id.ID():
		r.add("registered", CheckFail, "The server returned keys that don't match this agent. Don't trust this server.", "Contact whoever runs the server.")
	default:
		r.add("registered", CheckOK, "This agent is registered: others can send it messages.", "")
		r.CanUseInbox = true
	}
}

func nameSuffix(name string) string {
	if name == "" {
		return ""
	}
	return fmt.Sprintf(", named %q", name)
}

func isLocal(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// plainNetError explains common network errors without jargon.
func plainNetError(err error) string {
	var dns *net.DNSError
	var op *net.OpError
	s := err.Error()
	switch {
	case errors.As(err, &dns):
		return "the server's name doesn't exist (" + dns.Name + "). Check the address for typos."
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(s, "Timeout"):
		return "the server didn't answer in time."
	case strings.Contains(s, "connection refused"):
		return "nothing answers at that address (connection refused)."
	case strings.Contains(s, "certificate"):
		return "the server's HTTPS certificate isn't valid (" + s + ")."
	case errors.As(err, &op):
		return op.Err.Error() + "."
	}
	return s
}

func pathFix(dir string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("Add %s to your user PATH: [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ';%s', 'User'), then open a new terminal.", dir, dir)
	}
	return fmt.Sprintf("Add this line to your shell profile (~/.zshrc on a Mac, ~/.bashrc on Linux), then open a new terminal: export PATH=\"%s:$PATH\"", dir)
}

func sameFile(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// SourceText says where the server setting comes from, in words.
func SourceText(source string) string {
	return map[string]string{"flag": "the --server option", "ACS_SERVER": "the ACS_SERVER environment variable", "config": "acs's settings"}[source]
}

// checkPath checks that agents find this acs on PATH.
func (r *DoctorReport) checkPath() {
	if p, err := exec.LookPath("acs"); err != nil {
		dir := "the folder that holds acs"
		if exe, err := os.Executable(); err == nil {
			dir = filepath.Dir(exe)
		}
		r.add("path", CheckWarn, "acs isn't on your PATH, so AI agents may not find it.",
			pathFix(dir))
	} else if self, err := os.Executable(); err == nil && !sameFile(self, p) {
		r.add("path", CheckWarn, fmt.Sprintf("The acs on your PATH (%s) isn't this one (%s), so agents may run a different version.", p, self),
			"Remove the copy you don't use, or reinstall acs.")
	} else {
		r.add("path", CheckOK, "acs is installed at "+p+".", "")
	}
}
