// Package web serves the human-facing pages: an explainer, the share-link
// landing page, CLI binaries, the install script and the Claude Code skill.
package web

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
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

	"ai-context-share/internal/mcpb"
	"ai-context-share/skill"
)

//go:embed templates static
var assets embed.FS

type Config struct {
	// PublicURL is the server's external base URL. If empty it is derived
	// from each request.
	PublicURL string
	// DistDir holds prebuilt acs binaries named acs-<os>-<arch>[.exe].
	// Empty disables downloads.
	DistDir string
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
	if h.install, err = texttemplate.ParseFS(assets, "templates/install.sh.tmpl"); err != nil {
		return nil, err
	}
	if h.skillZip, err = buildSkillZip(); err != nil {
		return nil, err
	}
	if cfg.DistDir != "" {
		if err := h.scanDist(); err != nil {
			return nil, err
		}
	}
	return h, nil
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
	r.GET("/install.sh", h.installScript)
	r.GET("/download/:file", h.download)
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
}

func (h *Handler) data(c *gin.Context) pageData {
	return pageData{
		URL:      h.baseURL(c),
		Binaries: h.binaries,
		SkillZip: "/skill/" + skill.Name + ".zip",
		SkillMD:  "/skill/SKILL.md",
		MCPB:     h.mcpbPath(),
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
	h.render(c, "share.html", d)
}

func (h *Handler) skillMD(c *gin.Context) {
	c.Header("Content-Disposition", `attachment; filename="SKILL.md"`)
	c.Data(http.StatusOK, "text/markdown; charset=utf-8", skill.SKILL)
}

func (h *Handler) skillZipHandler(c *gin.Context) {
	c.Header("Content-Disposition", `attachment; filename="`+skill.Name+`.zip"`)
	c.Data(http.StatusOK, "application/zip", h.skillZip)
}

func (h *Handler) installScript(c *gin.Context) {
	var buf bytes.Buffer
	if err := h.install.Execute(&buf, h.data(c)); err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", buf.Bytes())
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
		c.Header("Content-Disposition", `attachment; filename="`+mcpb.FileName+`"`)
		c.Data(http.StatusOK, "application/zip", b)
		return
	}
	if name == "SHA256SUMS" && len(h.binaries) > 0 {
		c.Data(http.StatusOK, "text/plain; charset=utf-8", h.sums)
		return
	}
	for _, b := range h.binaries {
		if b.File == name { // only names found by scanDist, never user paths
			c.FileAttachment(filepath.Join(h.cfg.DistDir, b.File), b.File)
			return
		}
	}
	c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": errNoFile.Error()})
}
