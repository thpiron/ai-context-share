// Package web serves the human-facing pages: an explainer, the share-link
// landing page, CLI binaries, the install script and the Claude Code skill.
package web

import (
	"archive/zip"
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
	texttemplate "text/template"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/mcpb"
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
	// DistDir holds prebuilt acs binaries named acs-<os>-<arch>[.exe].
	// Empty disables downloads.
	DistDir string
	// OnDownload, if set, is called with the file name of each successful
	// download (a fixed set of names: binaries, checksums, extension, skill,
	// install scripts), for metrics.
	OnDownload func(file string)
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
	install  *texttemplate.Template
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
	if h.pages, err = htmltemplate.ParseFS(assets, "templates/*.html"); err != nil {
		return nil, err
	}
	if h.install, err = texttemplate.ParseFS(assets, "templates/install.*.tmpl"); err != nil {
		return nil, err
	}
	if h.skillZip, err = buildSkillZip(); err != nil {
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

func buildSkillZip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: skill.Name + "/SKILL.md", Method: zip.Deflate, Modified: time.Now()})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(skill.SKILL); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
	r.GET("/skill/SKILL.md", h.skillMD)
	r.GET("/skill/"+skill.Name+".zip", h.skillZipHandler)
	r.GET("/install.sh", h.installScript("install.sh.tmpl", "text/x-shellscript; charset=utf-8"))
	r.GET("/install.ps1", h.installScript("install.ps1.tmpl", "text/plain; charset=utf-8"))
	r.GET("/download/:file", h.download)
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
	URL      string
	Binaries []Binary
	SkillZip string
	SkillMD  string
	MCPB     string // empty when no binaries are available
	ShareID  string
	Decrypt  bool // the browser decryptor is available
	Agents   AgentConfigs
}

// AgentConfigs are ready-to-paste snippets for running `acs mcp` in other
// AI agents and MCP clients.
type AgentConfigs struct {
	MCPServers string // the common {"mcpServers": ...} JSON (Cursor, Windsurf, Gemini CLI, Cline, ...)
	VSCode     string // .vscode/mcp.json
	Codex      string // ~/.codex/config.toml
	AgentsMD   string // shell-only agents: fetch the skill and reference it
}

func agentConfigs(base string) AgentConfigs {
	server := map[string]any{"command": "acs", "args": []string{"mcp"}, "env": map[string]string{"ACS_SERVER": base}}
	indent := func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) }
	vscode := map[string]any{"type": "stdio", "command": "acs", "args": []string{"mcp"}, "env": map[string]string{"ACS_SERVER": base}}
	q, _ := json.Marshal(base) // a valid TOML basic string too: the URL is restricted to safe characters
	return AgentConfigs{
		MCPServers: indent(map[string]any{"mcpServers": map[string]any{"ai-context-share": server}}),
		VSCode:     indent(map[string]any{"servers": map[string]any{"ai-context-share": vscode}}),
		Codex:      "[mcp_servers.ai-context-share]\ncommand = \"acs\"\nargs = [\"mcp\"]\nenv = { ACS_SERVER = " + string(q) + " }",
		AgentsMD: "curl -fsSL " + base + "/skill/SKILL.md -o docs/ai-context-share.md\n" +
			"echo '- To share prompts or context with other AI agents, follow docs/ai-context-share.md (uses the acs CLI).' >> AGENTS.md",
	}
}

func (h *Handler) data(c *gin.Context) pageData {
	return pageData{
		URL:      h.baseURL(c),
		Binaries: h.binaries,
		SkillZip: "/skill/" + skill.Name + ".zip",
		SkillMD:  "/skill/SKILL.md",
		MCPB:     h.mcpbPath(),
		Agents:   agentConfigs(h.baseURL(c)),
		Decrypt:  h.wasm != nil,
	}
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

func (h *Handler) sharePage(c *gin.Context) {
	d := h.data(c)
	d.ShareID = c.Param("id")
	c.Header("Cache-Control", "no-store")
	if d.Decrypt {
		// Same policy as every page, plus permission to compile the decryptor.
		c.Header("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self' 'wasm-unsafe-eval'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	}
	h.render(c, "share.html", d)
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
	h.downloaded(skill.Name + ".zip")
	c.Header("Content-Disposition", `attachment; filename="`+skill.Name+`.zip"`)
	c.Data(http.StatusOK, "application/zip", h.skillZip)
}

// installScript renders an install script template with the server URL.
func (h *Handler) installScript(name, contentType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var buf bytes.Buffer
		if err := h.install.ExecuteTemplate(&buf, name, h.data(c)); err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		h.downloaded(strings.TrimSuffix(name, ".tmpl"))
		c.Data(http.StatusOK, contentType, buf.Bytes())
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
