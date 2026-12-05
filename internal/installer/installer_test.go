package installer

import (
	"os/exec"
	"strings"
	"testing"
)

var modes = map[string]Params{
	"release": {Base: AssetBase("v1.2.3"), PS1: AssetBase("v1.2.3") + "/install.ps1", Source: "release v1.2.3"},
	"server":  {Base: "https://acs.example.com/download", PS1: "https://acs.example.com/install.ps1", Server: "https://acs.example.com", Source: "https://acs.example.com/install.sh"},
}

func TestInstallSh(t *testing.T) {
	for name, p := range modes {
		b, err := Render("install.sh", p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, want := range []string{`BASE="${ACS_DOWNLOAD_BASE:-` + p.Base + `}"`, `SERVER="${ACS_SERVER:-` + p.Server + `}"`, "irm " + p.PS1 + " | iex", `"$BASE/SHA256SUMS"`, `"$BASE/SKILL.md"`} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		if sh, err := exec.LookPath("sh"); err == nil { // absent on some Windows machines
			cmd := exec.Command(sh, "-n")
			cmd.Stdin = strings.NewReader(s)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: sh -n: %v %s", name, err, out)
			}
		}
	}
}

func TestInstallPs1(t *testing.T) {
	for name, p := range modes {
		b, err := Render("install.ps1", p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, want := range []string{"else { '" + p.Base + "' }", "else { '" + p.Server + "' }", `"$base/SHA256SUMS"`, `"$base/SKILL.md"`} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		if pwsh, err := exec.LookPath("pwsh"); err == nil {
			cmd := exec.Command(pwsh, "-NoProfile", "-Command",
				"$e=$null; [void][System.Management.Automation.Language.Parser]::ParseInput([Console]::In.ReadToEnd(), [ref]$null, [ref]$e); if ($e) { $e | % { $_.ToString() }; exit 1 }")
			cmd.Stdin = strings.NewReader(s)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: install.ps1 does not parse: %s", name, out)
			}
		}
	}
}

func TestReleaseTag(t *testing.T) {
	for in, want := range map[string]string{
		"v1.2.3": "v1.2.3", "v0.1.0-rc.1": "v0.1.0-rc.1",
		"dev": "", "1.2.3": "", "a073b08-dirty": "", "v0.1.0-3-ga073b08": "", // git describe after a tag: not a release
		"v0.0.0-20261205123456-a073b08abcde": "",
	} {
		if got := ReleaseTag(in); got != want {
			t.Errorf("ReleaseTag(%q) = %q, want %q", in, got, want)
		}
	}
	if AssetBase("") != "https://github.com/thpiron/ai-context-share/releases/latest/download" || ReleasePage("v1.2.3") != "https://github.com/thpiron/ai-context-share/releases/tag/v1.2.3" {
		t.Error("release URLs")
	}
}
