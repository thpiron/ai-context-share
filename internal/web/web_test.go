package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/skill"
)

func newRouter(t *testing.T, cfg Config) (*gin.Engine, *Handler) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	h.Register(r)
	return r, h
}

func get(r http.Handler, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func fakeDist(t *testing.T) string {
	dir := t.TempDir()
	for _, f := range []string{"acs-linux-amd64", "acs-darwin-arm64", "acs-windows-amd64.exe", "acs-windows-arm64", "README", "acs-plan9-amd64"} {
		os.WriteFile(filepath.Join(dir, f), []byte("bin "+f), 0o755)
	}
	return dir
}

func TestIndex(t *testing.T) {
	r, _ := newRouter(t, Config{PublicURL: "https://acs.example.com/"})
	w := get(r, "/")
	body := w.Body.String()
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("index: %d %s", w.Code, w.Header())
	}
	for _, want := range []string{"export ACS_SERVER=https://acs.example.com", "/skill/ai-context-share.zip", "make install", "&lt;bob&#39;s agent id&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
	if strings.Contains(body, "install.sh | sh") {
		t.Error("install one-liner shown without binaries")
	}
}

func TestIndexWithBinaries(t *testing.T) {
	r, h := newRouter(t, Config{DistDir: fakeDist(t)})
	if n := len(h.Binaries()); n != 3 {
		t.Fatalf("want 3 binaries (bad names and windows without .exe skipped), got %d: %+v", n, h.Binaries())
	}
	body := get(r, "/", "Host", "acs.local:9000").Body.String()
	for _, want := range []string{"curl -fsSL http://acs.local:9000/install.sh | sh", "/download/acs-darwin-arm64", "macOS"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
}

func TestHostHeaderInjection(t *testing.T) {
	r, _ := newRouter(t, Config{DistDir: fakeDist(t)})
	for _, host := range []string{"evil$(id)", "x'; rm -rf ~; '", "a b"} {
		body := get(r, "/install.sh", "Host", host).Body.String()
		if !strings.Contains(body, "ACS_SERVER='"+fallbackURL+"'") {
			t.Errorf("host %q not replaced by fallback", host)
		}
	}
	if !strings.Contains(get(r, "/install.sh", "X-Forwarded-Proto", "https", "X-Forwarded-Host", "acs.example.com").Body.String(), "ACS_SERVER='https://acs.example.com'") {
		t.Error("forwarded headers ignored")
	}
	if _, err := New(Config{PublicURL: "https://x.com/'$(id)"}); err == nil {
		t.Error("unsafe public URL accepted")
	}
}

func TestSkillDownloads(t *testing.T) {
	r, _ := newRouter(t, Config{})
	if w := get(r, "/skill/SKILL.md"); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), skill.SKILL) {
		t.Fatalf("SKILL.md: %d", w.Code)
	}
	w := get(r, "/skill/ai-context-share.zip")
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "ai-context-share/SKILL.md" {
		t.Fatalf("zip contents: %v", zr.File)
	}
	f, _ := zr.File[0].Open()
	got, _ := io.ReadAll(f)
	if !bytes.Equal(got, skill.SKILL) {
		t.Fatal("zipped SKILL.md differs")
	}
}

func TestDownloads(t *testing.T) {
	r, _ := newRouter(t, Config{DistDir: fakeDist(t)})
	if w := get(r, "/download/acs-linux-amd64"); w.Code != 200 || w.Body.String() != "bin acs-linux-amd64" {
		t.Fatalf("download: %d %q", w.Code, w.Body.String())
	}
	sums := get(r, "/download/SHA256SUMS").Body.String()
	if strings.Count(sums, "\n") != 3 || !strings.Contains(sums, "  acs-windows-amd64.exe\n") {
		t.Fatalf("sums: %q", sums)
	}
	for _, p := range []string{"/download/README", "/download/acs-plan9-amd64", "/download/acs-windows-arm64", "/download/..%2Fgo.mod", "/download/foo"} {
		if w := get(r, p); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	r2, _ := newRouter(t, Config{})
	if w := get(r2, "/download/SHA256SUMS"); w.Code != 404 {
		t.Errorf("sums without binaries: %d", w.Code)
	}
}

func TestInstallScript(t *testing.T) {
	for name, cfg := range map[string]Config{"with": {PublicURL: "https://acs.example.com", DistDir: fakeDist(t)}, "without": {PublicURL: "https://acs.example.com"}} {
		r, _ := newRouter(t, cfg)
		body := get(r, "/install.sh").Body.String()
		if !strings.Contains(body, "ACS_SERVER='https://acs.example.com'") {
			t.Errorf("%s: missing URL", name)
		}
		if (name == "without") != strings.Contains(body, "does not offer prebuilt binaries") {
			t.Errorf("%s: wrong binaries branch", name)
		}
		if sh, err := exec.LookPath("sh"); err == nil { // absent on some Windows machines
			cmd := exec.Command(sh, "-n")
			cmd.Stdin = strings.NewReader(body)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: sh -n: %v %s", name, err, out)
			}
		}
		if !strings.Contains(body, "irm $ACS_SERVER/install.ps1 | iex") {
			t.Errorf("%s: install.sh does not point Windows shells to install.ps1", name)
		}

		ps := get(r, "/install.ps1").Body.String()
		if !strings.Contains(ps, "$server = 'https://acs.example.com'") {
			t.Errorf("%s: install.ps1 missing URL", name)
		}
		if (name == "without") != strings.Contains(ps, "does not offer prebuilt binaries") {
			t.Errorf("%s: install.ps1 wrong binaries branch", name)
		}
		if pwsh, err := exec.LookPath("pwsh"); err == nil {
			cmd := exec.Command(pwsh, "-NoProfile", "-Command",
				"$e=$null; [void][System.Management.Automation.Language.Parser]::ParseInput([Console]::In.ReadToEnd(), [ref]$null, [ref]$e); if ($e) { $e | % { $_.ToString() }; exit 1 }")
			cmd.Stdin = strings.NewReader(ps)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: install.ps1 does not parse: %s", name, out)
			}
		}
	}
	if body := get(newRouterOnly(t, Config{DistDir: fakeDist(t)}), "/").Body.String(); !strings.Contains(body, "/install.ps1 | iex") || !strings.Contains(body, "com.apple.quarantine") {
		t.Error("index missing Windows install or macOS quarantine note")
	}
}

func newRouterOnly(t *testing.T, cfg Config) *gin.Engine { r, _ := newRouter(t, cfg); return r }

func TestSharePage(t *testing.T) {
	r, _ := newRouter(t, Config{})
	w := get(r, "/s/abc<script>")
	if w.Code != 200 || strings.Contains(w.Body.String(), "abc<script>") || !strings.Contains(w.Body.String(), "/static/share.js") {
		t.Fatalf("share page: %d", w.Code)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("share page cacheable")
	}
	for _, p := range []string{"/static/style.css", "/static/share.js", "/static/copy.js", "/static/icon.svg"} {
		if w := get(r, p); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestDesktopExtension(t *testing.T) {
	r, _ := newRouter(t, Config{PublicURL: "https://acs.example.com", DistDir: fakeDist(t)})
	body := get(r, "/").Body.String()
	for _, want := range []string{`href="/download/ai-context-share.mcpb"`, `&#34;ACS_SERVER&#34;: &#34;https://acs.example.com&#34;`, "claude mcp add ai-context-share -e ACS_SERVER=https://acs.example.com -- acs mcp"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
	w := get(r, "/download/ai-context-share.mcpb")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "ai-context-share.mcpb") {
		t.Fatalf("mcpb: %d", w.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"manifest.json", "server/launch.sh", "server/acs-linux-amd64", "server/acs-darwin-arm64", "server/acs-windows-amd64.exe"} {
		if !names[want] {
			t.Errorf("bundle missing %s (has %v)", want, names)
		}
	}
	f, _ := zr.Open("manifest.json")
	m, _ := io.ReadAll(f)
	if !bytes.Contains(m, []byte(`"default": "https://acs.example.com"`)) {
		t.Errorf("manifest default URL wrong: %s", m)
	}

	r2, _ := newRouter(t, Config{})
	if w := get(r2, "/download/ai-context-share.mcpb"); w.Code != 404 {
		t.Errorf("mcpb without binaries: %d", w.Code)
	}
	if strings.Contains(get(r2, "/").Body.String(), ".mcpb") {
		t.Error("mcpb button shown without binaries")
	}
}

func TestAgentConfigs(t *testing.T) {
	const url = "https://acs.example.com"
	a := agentConfigs(url)
	for name, js := range map[string]string{"mcpServers": a.MCPServers, "vscode": a.VSCode} {
		var v map[string]map[string]map[string]any
		if err := json.Unmarshal([]byte(js), &v); err != nil {
			t.Fatalf("%s: invalid JSON: %v\n%s", name, err, js)
		}
		for _, servers := range v {
			s := servers["ai-context-share"]
			if s["command"] != "acs" || s["env"].(map[string]any)["ACS_SERVER"] != url {
				t.Errorf("%s: %v", name, s)
			}
		}
	}
	if !strings.Contains(a.Codex, `env = { ACS_SERVER = "`+url+`" }`) || !strings.Contains(a.AgentsMD, url+"/skill/SKILL.md") {
		t.Errorf("codex/agents.md snippets: %q %q", a.Codex, a.AgentsMD)
	}

	r, _ := newRouter(t, Config{PublicURL: url})
	body := get(r, "/").Body.String()
	for _, want := range []string{`id="agents"`, "[mcp_servers.ai-context-share]", "&#34;servers&#34;", "ACS_HOME"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
}

func TestBrowserDecryptor(t *testing.T) {
	r, h := newRouter(t, Config{})
	page := get(r, "/s/abc")
	csp := page.Header().Get("Content-Security-Policy")
	if h.wasm == nil {
		// Built by `make wasm`; without it the page must not offer decryption.
		if strings.Contains(page.Body.String(), "Decrypt in this browser") || get(r, "/wasm/decrypt.wasm").Code != 404 {
			t.Error("decryptor offered but not built")
		}
		t.Skip("decryptor not built: run make wasm")
	}
	if !strings.Contains(page.Body.String(), "Decrypt in this browser") || !strings.Contains(page.Body.String(), "/wasm/wasm_exec.js") {
		t.Error("share page doesn't offer decryption")
	}
	if !strings.Contains(csp, "script-src 'self' 'wasm-unsafe-eval'") || !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("share page CSP: %q", csp)
	}
	if get(r, "/").Header().Get("Content-Security-Policy") != "" {
		t.Error("wasm CSP leaked to other pages")
	}
	w := get(r, "/wasm/decrypt.wasm", "Accept-Encoding", "gzip, br")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/wasm" || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("wasm gzip: %d %v", w.Code, w.Header())
	}
	if w := get(r, "/wasm/decrypt.wasm"); !bytes.HasPrefix(w.Body.Bytes(), []byte("\x00asm")) || w.Header().Get("Content-Encoding") != "" {
		t.Error("wasm identity encoding")
	}
	if w := get(r, "/wasm/wasm_exec.js"); w.Code != 200 || !strings.Contains(w.Body.String(), "globalThis.Go") {
		t.Error("wasm_exec.js")
	}
}
