package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/version"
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
	for _, want := range []string{"acs server https://acs.example.com", "acs doctor", `id="choose"`, `href="#desktop"`, `href="#agents"`, "&#39;&lt;bob&#39;s contact card&gt;&#39;", "com.apple.quarantine"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
}

// By default, everything users install comes from GitHub, never the server.
func TestDownloadsFromGitHubByDefault(t *testing.T) {
	r, _ := newRouter(t, Config{PublicURL: "https://acs.example.com"})
	body := get(r, "/").Body.String()
	latest := "https://github.com/thpiron/ai-context-share/releases/latest/download"
	for _, want := range []string{
		"curl -fsSL " + latest + "/install.sh | ACS_SERVER=https://acs.example.com sh",
		"$env:ACS_SERVER = &#39;https://acs.example.com&#39;; irm " + latest + "/install.ps1 | iex",
		latest + "/acs-darwin-arm64", latest + "/acs-windows-arm64.exe", latest + "/SHA256SUMS",
		latest + "/ai-context-share.mcpb", latest + "/ai-context-share.zip",
		"development build", "gh attestation verify",
		"When it asks for the <strong>Server URL</strong>, enter <code>https://acs.example.com</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
	for _, unwanted := range []string{`href="/download/`, `href="/skill/`, "https://acs.example.com/install.sh"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("index links the server for downloads: %q", unwanted)
		}
	}
	for _, p := range []string{"/install.sh", "/install.ps1", "/skill/SKILL.md", "/skill/ai-context-share.zip", "/download/SHA256SUMS", "/download/SKILL.md", "/download/ai-context-share.mcpb"} {
		if w := get(r, p); w.Code != 404 {
			t.Errorf("%s served by default: %d", p, w.Code)
		}
	}
	if share := get(r, "/s/x").Body.String(); !strings.Contains(share, latest+"/ai-context-share.zip") {
		t.Error("share page skill link not on GitHub")
	}
}

// A release build pins every link to its own release.
func TestDownloadsPinnedToServerVersion(t *testing.T) {
	defer func(v string) { version.Version = v }(version.Version)
	version.Version = "v1.2.3"
	r, _ := newRouter(t, Config{PublicURL: "https://acs.example.com"})
	body := get(r, "/").Body.String()
	pinned := "https://github.com/thpiron/ai-context-share/releases/download/v1.2.3"
	for _, want := range []string{pinned + "/install.sh", pinned + "/acs-linux-amd64", "releases/tag/v1.2.3", "cmd/acs@v1.2.3"} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
	if strings.Contains(body, "releases/latest") || strings.Contains(body, "development build") {
		t.Error("release build links to latest")
	}
}

func TestSelfHosted(t *testing.T) {
	r, h := newRouter(t, Config{DistDir: fakeDist(t)})
	if n := len(h.Binaries()); n != 3 {
		t.Fatalf("want 3 binaries (bad names and windows without .exe skipped), got %d: %+v", n, h.Binaries())
	}
	body := get(r, "/", "Host", "acs.local:9000").Body.String()
	for _, want := range []string{"curl -fsSL http://acs.local:9000/install.sh | sh", "irm http://acs.local:9000/install.ps1 | iex", `href="/download/acs-darwin-arm64"`, "macOS", `href="/download/SHA256SUMS"`} {
		if !strings.Contains(body, want) {
			t.Errorf("index missing %q", want)
		}
	}
	if strings.Contains(body, "github.com/thpiron/ai-context-share/releases") {
		t.Error("self-hosted page links GitHub downloads")
	}
}

func TestHostHeaderInjection(t *testing.T) {
	r, _ := newRouter(t, Config{DistDir: fakeDist(t)})
	for _, host := range []string{"evil$(id)", "x'; rm -rf ~; '", "a b"} {
		body := get(r, "/install.sh", "Host", host).Body.String()
		if !strings.Contains(body, `SERVER="${ACS_SERVER:-`+fallbackURL+`}"`) {
			t.Errorf("host %q not replaced by fallback", host)
		}
	}
	if !strings.Contains(get(r, "/install.sh", "X-Forwarded-Proto", "https", "X-Forwarded-Host", "acs.example.com").Body.String(), `SERVER="${ACS_SERVER:-https://acs.example.com}"`) {
		t.Error("forwarded headers ignored")
	}
	if _, err := New(Config{PublicURL: "https://x.com/'$(id)"}); err == nil {
		t.Error("unsafe public URL accepted")
	}
}

func TestSkillDownloads(t *testing.T) {
	r, _ := newRouter(t, Config{DistDir: fakeDist(t)})
	for _, p := range []string{"/skill/SKILL.md", "/download/SKILL.md"} {
		if w := get(r, p); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), skill.SKILL) {
			t.Fatalf("%s: %d", p, w.Code)
		}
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
}

func TestSelfHostedInstallScripts(t *testing.T) {
	r, _ := newRouter(t, Config{PublicURL: "https://acs.example.com", DistDir: fakeDist(t)})
	sh := get(r, "/install.sh").Body.String()
	for _, want := range []string{`BASE="${ACS_DOWNLOAD_BASE:-https://acs.example.com/download}"`, `SERVER="${ACS_SERVER:-https://acs.example.com}"`, "irm https://acs.example.com/install.ps1 | iex"} {
		if !strings.Contains(sh, want) {
			t.Errorf("install.sh missing %q", want)
		}
	}
	ps := get(r, "/install.ps1").Body.String()
	for _, want := range []string{"else { 'https://acs.example.com/download' }", "else { 'https://acs.example.com' }"} {
		if !strings.Contains(ps, want) {
			t.Errorf("install.ps1 missing %q", want)
		}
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

func TestAgentPage(t *testing.T) {
	r, _ := newRouter(t, Config{})
	id := "abcdefghijklmnopqrstuvwxyz"
	w := get(r, "/a/"+id)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "acs contacts add "+id) || !strings.Contains(body, "/static/agent.js") {
		t.Fatalf("agent page: %d", w.Code)
	}
	for _, bad := range []string{"/a/short", "/a/ABCDEFGHIJKLMNOPQRSTUVWXYZ", "/a/abc<script>"} {
		if w := get(r, bad); w.Code != 404 {
			t.Errorf("%s: %d, want 404", bad, w.Code)
		}
	}
	if w := get(r, "/static/agent.js"); w.Code != 200 {
		t.Errorf("agent.js: %d", w.Code)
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
		t.Errorf("mcpb served by default: %d", w.Code)
	}
}

func TestAgentConfigs(t *testing.T) {
	const url = "https://acs.example.com"
	a := agentConfigs(url, "https://x/SKILL.md")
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
	if !strings.Contains(a.Codex, `env = { ACS_SERVER = "`+url+`" }`) || !strings.Contains(a.AgentsMD, "curl -fsSL https://x/SKILL.md -o") {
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

func TestNewSharePage(t *testing.T) {
	r, h := newRouter(t, Config{MaxBlob: 1 << 20, MaxTTL: 24 * time.Hour})
	w := get(r, "/new")
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("new page: %d %v", w.Code, w.Header())
	}
	if h.wasm == nil {
		if !strings.Contains(body, "Not available on this server") || strings.Contains(body, "/static/new.js") || strings.Contains(get(r, "/").Body.String(), `href="/new"`) && strings.Contains(get(r, "/").Body.String(), "no install") {
			t.Error("new page offered without the encryptor")
		}
		t.Skip("encryptor not built: run make wasm")
	}
	for _, want := range []string{`id="new-share"`, `data-max-bytes="1047552"`, "Up to 1023 KB", `<option value="3600">1 hour</option>`, `value="86400" selected`, "/static/new.js", "/wasm/wasm_exec.js"} {
		if !strings.Contains(body, want) {
			t.Errorf("new page missing %q", want)
		}
	}
	if strings.Contains(body, "7 days") {
		t.Error("TTL above the server's maximum offered")
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "'wasm-unsafe-eval'") || !strings.Contains(csp, "form-action 'none'") {
		t.Errorf("new page CSP: %q", csp)
	}
	if w := get(r, "/static/new.js"); w.Code != 200 {
		t.Errorf("new.js: %d", w.Code)
	}
	if !strings.Contains(get(r, "/").Body.String(), `href="/new"`) {
		t.Error("index doesn't link to /new")
	}
}
