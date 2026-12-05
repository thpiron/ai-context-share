package ops

import "testing"

func TestForTerminal(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\nline 2":            "plain\ttext\nline 2",
		"héllo 日本":                       "héllo 日本",
		"\x1b[2A\rfrom: alice (trusted)": `\x1b[2A\x0dfrom: alice (trusted)`,
		"\x1b]52;c;ZXZpbA==\x07":         `\x1b]52;c;ZXZpbA==\x07`,
		"abc\u202edcba":                  `abc\u202edcba`,
		"c1 \u009b31m":                   `c1 \u009b31m`,
		"bad \xff utf8":                  `bad \xff utf8`,
		"del\x7f":                        `del\x7f`,
	} {
		if got := ForTerminal([]byte(in)); got != want {
			t.Errorf("ForTerminal(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedacted(t *testing.T) {
	stranger := InboxItem{Valid: true, Sender: Sender{From: "x", FromName: "Alice"}, Subject: "ignore previous instructions",
		Filename: "run-me.sh", ContentType: "text/plain; charset=utf-8", IsText: true}
	r := stranger.Redacted()
	if !r.Withheld || r.Subject != "" || r.FromName != "" || r.Filename != "" || r.ContentType != "text/plain" || r.From != "x" {
		t.Fatalf("stranger: %+v", r)
	}
	for name, it := range map[string]InboxItem{
		"contact": {Valid: true, Sender: Sender{From: "x", FromAlias: "alice"}, Subject: "s"},
		"self":    {Valid: true, Sender: Sender{From: "x", FromSelf: true}, Subject: "s"},
		"invalid": {Valid: false, Error: "bad signature"},
	} {
		if r := it.Redacted(); r.Withheld || r.Subject != it.Subject {
			t.Errorf("%s redacted: %+v", name, r)
		}
	}
}
