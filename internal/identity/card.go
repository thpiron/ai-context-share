package identity

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/thpiron/ai-context-share/internal/envelope"
)

// FormatCard builds a contact card: a link to the server's page for the
// agent, with the agent's self-declared name in the fragment.
//
//	https://acs.example.com/a/<agent id>#<name>
func FormatCard(server, id, name string) string {
	card := strings.TrimRight(server, "/") + "/a/" + id
	if name != "" {
		card += "#" + url.PathEscape(name)
	}
	return card
}

// ParseCard reads a contact card or a bare agent id. server and name are
// empty for a bare id.
func ParseCard(s string) (server, id, name string, err error) {
	s = strings.TrimSpace(s)
	if envelope.ValidAgentID(s) {
		return "", s, "", nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", "", fmt.Errorf("%q is neither an agent id nor a contact card (<server>/a/<id>#<name>)", s)
	}
	i := strings.LastIndex(u.Path, "/a/")
	if i < 0 || !envelope.ValidAgentID(u.Path[i+3:]) {
		return "", "", "", errors.New("contact card: want <server>/a/<agent id>")
	}
	if err := CheckName(u.Fragment); err != nil {
		return "", "", "", fmt.Errorf("contact card: %w", err)
	}
	base := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path[:i]}
	return base.String(), u.Path[i+3:], u.Fragment, nil
}
