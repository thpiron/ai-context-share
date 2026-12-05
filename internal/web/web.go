// Package web serves the human-facing pages: an explainer and the share-link
// landing page with its in-browser decryptor.
//
// By default, the pages send people to the GitHub release that matches this
// server's version for everything they install (CLI, install scripts, skill,
// Desktop extension), so a server never supplies the client code that is
// supposed to protect against it. With Config.DistDir set, the server serves
// those files itself instead (air-gapped or fully self-hosted setups).
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/installer"
	"github.com/thpiron/ai-context-share/internal/mcpb"
	"github.com/thpiron/ai-context-share/internal/version"
	"github.com/thpiron/ai-context-share/skill"
)

//go:embed templates static
var assets embed.FS

// wasmFS holds the browser decryptor built by `make wasm` (see wasm/README.md).
// Without it the share page only shows the CLI command.
//
//go:embed wasm
var wasmFS embed.FS

type Config struct {
	// PublicURL is the server's external base URL. If empty it is derived
	// from each request.
	PublicURL string
	// DistDir holds prebuilt acs binaries named acs-<os>-<arch>[.exe]. When
	// set, the server serves them, with install scripts, the skill and the
	// Desktop extension. Empty (the default) points users to GitHub releases.
	DistDir string
	// OnDownload, if set, is called with the file name of each successful
	// download (a fixed set of names: binaries, checksums, extension, skill,
	// install scripts), for metrics.
	OnDownload func(file string)
	// MaxBlob and MaxTTL are the server's limits, shown on the new-share page.
	MaxBlob int64
	MaxTTL  time.Duration
}

// Binary is a downloadable acs build.
type Binary struct {
	File   string
	OS     string
	Arch   string
	Size   int64
	SHA256 string
}

func (b Binary) OSLabel() string {
	return map[string]string{"linux": "Linux", "darwin": "macOS", "windows": "Windows"}[b.OS]
}

func (b Binary) ArchLabel() string {
	return map[string]string{"amd64": "x86-64", "arm64": "ARM64"}[b.Arch]
}

func (b Binary) SizeLabel() string { return fmt.Sprintf("%.1f MB", float64(b.Size)/1e6) }

var binaryName = regexp.MustCompile(`^acs-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

type Handler struct {
	cfg      Config
	pages    *htmltemplate.Template
	skillZip []byte
	binaries []Binary
	sums     []byte
	started  time.Time

	// Browser decryptor; nil when not built.
	wasm, wasmGz, wasmExec []byte

	mcpbMu    sync.Mutex
	mcpbCache map[string][]byte // Desktop Extension bundle per base URL
}

// New validates cfg, parses the embedded templates, builds the skill zip and
// checksums every binary in cfg.DistDir.
func New(cfg Config) (*Handler, error) {
	if cfg.PublicURL != "" {
		cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
		if !validBaseURL(cfg.PublicURL) {
			return nil, fmt.Errorf("web: invalid public URL %q", cfg.PublicURL)
		}
	}
	h := &Handler{cfg: cfg, started: time.Now(), mcpbCache: map[string][]byte{}}
	var err error
	if h.pages, err = htmltemplate.New("").Funcs(htmltemplate.FuncMap{"bytes": humanBytes}).ParseFS(assets, "templates/*.html"); err != nil {
		return nil, err
	}
	if h.skillZip, err = skill.Zip(time.Now()); err != nil {
		return nil, err
	}
	if err := h.loadWasm(); err != nil {
		return nil, err
	}
	if cfg.DistDir != "" {
		if err := h.scanDist(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

func (h *Handler) loadWasm() error {
	bin, err1 := wasmFS.ReadFile("wasm/decrypt.wasm")
	exec, err2 := wasmFS.ReadFile("wasm/wasm_exec.js")
	if err1 != nil || err2 != nil {
		return nil // not built: fall back to the CLI command
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write(bin); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	h.wasm, h.wasmGz, h.wasmExec = bin, buf.Bytes(), exec
	return nil
}

func (h *Handler) scanDist() error {
	entries, err := os.ReadDir(h.cfg.DistDir)
	if err != nil {
		return fmt.Errorf("web: dist dir: %w", err)
	}
	var sums strings.Builder
	for _, e := range entries {
		m := binaryName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() || (m[1] == "windows") != (m[3] == ".exe") {
			continue
		}
		f, err := os.Open(filepath.Join(h.cfg.DistDir, e.Name()))
		if err != nil {
			return err
		}
		hash := sha256.New()
		n, err := io.Copy(hash, f)
		f.Close()
		if err != nil {
			return err
		}
		b := Binary{File: e.Name(), OS: m[1], Arch: m[2], Size: n, SHA256: hex.EncodeToString(hash.Sum(nil))}
		h.binaries = append(h.binaries, b)
		fmt.Fprintf(&sums, "%s  %s\n", b.SHA256, b.File)
	}
	order := map[string]int{"linux": 0, "darwin": 1, "windows": 2}
	sort.Slice(h.binaries, func(i, j int) bool {
		a, b := h.binaries[i], h.binaries[j]
		if a.OS != b.OS {
			return order[a.OS] < order[b.OS]
		}
		return a.Arch < b.Arch
	})
	h.sums = []byte(sums.String())
	return nil
}

// Binaries lists the downloadable builds.
func (h *Handler) Binaries() []Binary { return h.binaries }

// Register mounts the pages on r.
func (h *Handler) Register(r *gin.Engine) {
	static, _ := fs.Sub(assets, "static")
	r.StaticFS("/static", http.FS(static))
	r.GET("/", h.index)
	r.GET("/s/:id", h.sharePage)
	r.GET("/new", h.newPage)
	r.GET("/a/:id", h.agentPage)
	if h.selfHosted() {
		r.GET("/skill/SKILL.md", h.skillMD)
		r.GET("/skill/"+skill.ZipName, h.skillZipHandler)
		r.GET("/install.sh", h.installScript("install.sh", "text/x-shellscript; charset=utf-8"))
		r.GET("/install.ps1", h.installScript("install.ps1", "text/plain; charset=utf-8"))
		r.GET("/download/:file", h.download)
	}
	if h.wasm != nil {
		r.GET("/wasm/decrypt.wasm", h.wasmHandler)
		r.GET("/wasm/wasm_exec.js", func(c *gin.Context) {
			c.Data(http.StatusOK, "text/javascript; charset=utf-8", h.wasmExec)
		})
	}
}

func (h *Handler) wasmHandler(c *gin.Context) {
	c.Header("Vary", "Accept-Encoding")
	if strings.Contains(c.GetHeader("Accept-Encoding"), "gzip") {
		c.Header("Content-Encoding", "gzip")
		c.Data(http.StatusOK, "application/wasm", h.wasmGz)
		return
	}
	c.Data(http.StatusOK, "application/wasm", h.wasm)
}

// validBaseURL accepts http(s)://host[:port][/path] made of characters that
// are safe to embed in HTML and in a single-quoted shell string.
var safeURL = regexp.MustCompile(`^https?://[A-Za-z0-9.\-\[\]:]+(/[A-Za-z0-9._~\-/]*)?$`)

func validBaseURL(s string) bool {
	if !safeURL.MatchString(s) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Host != ""
}

const fallbackURL = "http://localhost:8080"

// baseURL is the configured public URL, or one derived from the request.
// Derived values are validated because the Host header is client-controlled
// and ends up inside a shell script.
func (h *Handler) baseURL(c *gin.Context) string {
	if h.cfg.PublicURL != "" {
		return h.cfg.PublicURL
	}
	scheme := "http"
	if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host := c.Request.Host
	if fh := c.GetHeader("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	u := scheme + "://" + host
	if !validBaseURL(u) {
		return fallbackURL
	}
	return u
}

type pageData struct {
	URL     string
	Dist    Dist
	ShareID string
	AgentID string
	Decrypt bool // the browser decryptor is available
	Agents  AgentConfigs
	// New-share page.
	MaxBytes int64 // largest plaintext that fits, about; 0 if unknown
	TTLs     []TTLOption
}

// TTLOption is a choice in the new-share page's expiry menu.
type TTLOption struct {
	Seconds  int64
	Label    string
	Selected bool
}

// Dist says where users get what they install: the GitHub release matching
// this server (default) or this server itself (Config.DistDir).
type Dist struct {
	SelfHosted  bool
	Version     string // this server's version
	Tag         string // the release matching this server; "" for development builds
	ReleasePage string
	InstallSh   string // one-line install commands
	InstallPS1  string
	Files       []Download
	Sums        string
	MCPB        string // "" when a self-hosted server has no bundleable binaries
	SkillZip    string
	SkillMD     string
	SkillURL    string // absolute URL of SKILL.md
}

// Download is one CLI binary in the downloads table.
type Download struct {
	Label  string
	Name   string
	URL    string
	Size   string // self-hosted only
	SHA256 string // self-hosted only
}

// releasePlatforms are the CLI builds every release publishes.
var releasePlatforms = []Binary{
	{OS: "linux", Arch: "amd64"}, {OS: "linux", Arch: "arm64"},
	{OS: "darwin", Arch: "arm64"}, {OS: "darwin", Arch: "amd64"},
	{OS: "windows", Arch: "amd64"}, {OS: "windows", Arch: "arm64"},
}

func (h *Handler) selfHosted() bool { return len(h.binaries) > 0 }

func (h *Handler) dist(base string) Dist {
	d := Dist{Version: version.Version, Tag: installer.ReleaseTag(version.Version)}
	if h.selfHosted() {
		d.SelfHosted = true
		d.InstallSh = "curl -fsSL " + base + "/install.sh | sh"
		d.InstallPS1 = "irm " + base + "/install.ps1 | iex"
		for _, b := range h.binaries {
			d.Files = append(d.Files, Download{Label: b.OSLabel() + " " + b.ArchLabel(), Name: b.File, URL: "/download/" + b.File, Size: b.SizeLabel(), SHA256: b.SHA256})
		}
		d.Sums = "/download/SHA256SUMS"
		d.MCPB = h.mcpbPath()
		d.SkillZip, d.SkillMD, d.SkillURL = "/skill/"+skill.ZipName, "/skill/SKILL.md", base+"/skill/SKILL.md"
		return d
	}
	assets := installer.AssetBase(d.Tag)
	d.ReleasePage = installer.ReleasePage(d.Tag)
	d.InstallSh = "curl -fsSL " + assets + "/install.sh | ACS_SERVER=" + base + " sh"
	d.InstallPS1 = "$env:ACS_SERVER = '" + base + "'; irm " + assets + "/install.ps1 | iex"
	for _, b := range releasePlatforms {
		name := "acs-" + b.OS + "-" + b.Arch
		if b.OS == "windows" {
			name += ".exe"
		}
		d.Files = append(d.Files, Download{Label: b.OSLabel() + " " + b.ArchLabel(), Name: name, URL: assets + "/" + name})
	}
	d.Sums = assets + "/SHA256SUMS"
	d.MCPB = assets + "/" + mcpb.FileName
	d.SkillZip, d.SkillMD, d.SkillURL = assets+"/"+skill.ZipName, assets+"/SKILL.md", assets+"/SKILL.md"
	return d
}

// AgentConfigs are ready-to-paste snippets for running `acs mcp` in other
// AI agents and MCP clients.
type AgentConfigs struct {
	MCPServers string // the common {"mcpServers": ...} JSON (Cursor, Windsurf, Gemini CLI, Cline, ...)
	VSCode     string // .vscode/mcp.json
	Codex      string // ~/.codex/config.toml
	AgentsMD   string // shell-only agents: fetch the skill and reference it
}

func agentConfigs(base, skillURL string) AgentConfigs {
	server := map[string]any{"command": "acs", "args": []string{"mcp"}, "env": map[string]string{"ACS_SERVER": base}}
	indent := func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) }
	vscode := map[string]any{"type": "stdio", "command": "acs", "args": []string{"mcp"}, "env": map[string]string{"ACS_SERVER": base}}
	q, _ := json.Marshal(base) // a valid TOML basic string too: the URL is restricted to safe characters
	return AgentConfigs{
		MCPServers: indent(map[string]any{"mcpServers": map[string]any{"ai-context-share": server}}),
		VSCode:     indent(map[string]any{"servers": map[string]any{"ai-context-share": vscode}}),
		Codex:      "[mcp_servers.ai-context-share]\ncommand = \"acs\"\nargs = [\"mcp\"]\nenv = { ACS_SERVER = " + string(q) + " }",
		AgentsMD: "curl -fsSL " + skillURL + " -o docs/ai-context-share.md\n" +
			"echo '- To share prompts or context with other AI agents, follow docs/ai-context-share.md (uses the acs CLI).' >> AGENTS.md",
	}
}

func (h *Handler) data(c *gin.Context) pageData {
	base := h.baseURL(c)
	d := h.dist(base)
	return pageData{URL: base, Dist: d, Agents: agentConfigs(base, d.SkillURL), Decrypt: h.wasm != nil}
}

func (h *Handler) mcpbPath() string {
	if len(h.binaries) == 0 {
		return ""
	}
	return "/download/" + mcpb.FileName
}

// desktopBundle builds (once per base URL) the Claude Desktop Extension, with
// the server URL pre-filled as the default setting.
func (h *Handler) desktopBundle(c *gin.Context, base string) ([]byte, error) {
	h.mcpbMu.Lock()
	defer h.mcpbMu.Unlock()
	if b, ok := h.mcpbCache[base]; ok {
		return b, nil
	}
	var buf bytes.Buffer
	if err := mcpb.Build(c, &buf, base, h.cfg.DistDir); err != nil {
		return nil, err
	}
	if len(h.mcpbCache) >= 8 { // base URLs come from request headers: bound the cache
		clear(h.mcpbCache)
	}
	h.mcpbCache[base] = buf.Bytes()
	return buf.Bytes(), nil
}

func (h *Handler) render(c *gin.Context, name string, d pageData) {
	var buf bytes.Buffer
	if err := h.pages.ExecuteTemplate(&buf, name, d); err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", buf.Bytes())
}

func (h *Handler) index(c *gin.Context) { h.render(c, "index.html", h.data(c)) }

// wasmCSP is the policy of every page, plus permission to compile the
// WebAssembly encryptor and decryptor.
const wasmCSP = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self' 'wasm-unsafe-eval'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// newPage encrypts text or a file in the browser and uploads only the
// ciphertext: sharing with nothing installed.
func (h *Handler) newPage(c *gin.Context) {
	d := h.data(c)
	if h.cfg.MaxBlob > 0 {
		d.MaxBytes = h.cfg.MaxBlob - 1024 // age and header overhead
	}
	maxTTL := h.cfg.MaxTTL
	if maxTTL == 0 {
		maxTTL = 7 * 24 * time.Hour
	}
	for _, o := range []struct {
		d time.Duration
		l string
	}{{time.Hour, "1 hour"}, {24 * time.Hour, "1 day"}, {7 * 24 * time.Hour, "7 days"}} {
		if o.d <= maxTTL {
			d.TTLs = append(d.TTLs, TTLOption{Seconds: int64(o.d / time.Second), Label: o.l, Selected: o.d == 24*time.Hour})
		}
	}
	c.Header("Cache-Control", "no-store")
	if d.Decrypt {
		c.Header("Content-Security-Policy", wasmCSP)
	}
	h.render(c, "new.html", d)
}

func (h *Handler) sharePage(c *gin.Context) {
	d := h.data(c)
	d.ShareID = c.Param("id")
	c.Header("Cache-Control", "no-store")
	if d.Decrypt {
		c.Header("Content-Security-Policy", wasmCSP)
	}
	h.render(c, "share.html", d)
}

// agentPage shows a contact card: <server>/a/<agent id>#<name>. Agent ids are
// public (GET /v1/agents/:id), so the page reveals nothing, and it doesn't
// say whether the agent is registered. The name, in the fragment, never
// reaches the server.
func (h *Handler) agentPage(c *gin.Context) {
	id := c.Param("id")
	if !envelope.ValidAgentID(id) {
		c.Status(http.StatusNotFound)
		return
	}
	d := h.data(c)
	d.AgentID = id
	h.render(c, "agent.html", d)
}

func (h *Handler) downloaded(file string) {
	if h.cfg.OnDownload != nil {
		h.cfg.OnDownload(file)
	}
}

func (h *Handler) skillMD(c *gin.Context) {
	h.downloaded("SKILL.md")
	c.Header("Content-Disposition", `attachment; filename="SKILL.md"`)
	c.Data(http.StatusOK, "text/markdown; charset=utf-8", skill.SKILL)
}

func (h *Handler) skillZipHandler(c *gin.Context) {
	h.downloaded(skill.ZipName)
	c.Header("Content-Disposition", `attachment; filename="`+skill.ZipName+`"`)
	c.Data(http.StatusOK, "application/zip", h.skillZip)
}

// installScript serves an install script that downloads from this server
// (self-hosted mode only).
func (h *Handler) installScript(name, contentType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		base := h.baseURL(c)
		b, err := installer.Render(name, installer.Params{
			Base: base + "/download", PS1: base + "/install.ps1", Server: base, Source: base + "/" + name,
		})
		if err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		h.downloaded(name)
		c.Data(http.StatusOK, contentType, b)
	}
}

var errNoFile = errors.New("not found")

func (h *Handler) download(c *gin.Context) {
	name := c.Param("file")
	if name == mcpb.FileName && len(h.binaries) > 0 {
		b, err := h.desktopBundle(c, h.baseURL(c))
		if err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		h.downloaded(name)
		c.Header("Content-Disposition", `attachment; filename="`+mcpb.FileName+`"`)
		c.Data(http.StatusOK, "application/zip", b)
		return
	}
	if name == "SKILL.md" { // the install scripts fetch it next to the binaries
		h.downloaded(name)
		c.Data(http.StatusOK, "text/markdown; charset=utf-8", skill.SKILL)
		return
	}
	if name == "SHA256SUMS" && len(h.binaries) > 0 {
		h.downloaded(name)
		c.Data(http.StatusOK, "text/plain; charset=utf-8", h.sums)
		return
	}
	for _, b := range h.binaries {
		if b.File == name { // only names found by scanDist, never user paths
			h.downloaded(b.File)
			c.FileAttachment(filepath.Join(h.cfg.DistDir, b.File), b.File)
			return
		}
	}
	c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": errNoFile.Error()})
}

// humanBytes formats a size for people: 1048576 -> "1 MB".
func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<20)), ".0") + " MB"
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
