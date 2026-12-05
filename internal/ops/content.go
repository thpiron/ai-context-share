package ops

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/thpiron/ai-context-share/internal/envelope"
)

// Content is what gets shared or sent: bytes with a type and, for a file,
// its name.
type Content struct {
	Data        []byte
	ContentType string
	Filename    string
}

func (c Content) payload() envelope.Payload {
	return envelope.Payload{ContentType: c.ContentType, Filename: c.Filename, Content: c.Data}
}

// Text is content typed in, piped in or passed as an argument.
func Text(b []byte) Content {
	return Content{Data: b, ContentType: DetectType("", b)}
}

// File reads a file to share or send, keeping its base name.
func File(path string) (Content, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Content{}, err
	}
	name := filepath.Base(path)
	if envelope.CheckFilename(name) != nil {
		name = ""
	}
	return Content{Data: b, ContentType: DetectType(name, b), Filename: name}, nil
}

// DetectType guesses a content type: from the file extension, else plain
// text for valid UTF-8, else by sniffing the bytes.
func DetectType(filename string, b []byte) string {
	if ext := filepath.Ext(filename); ext != "" {
		if t := mime.TypeByExtension(strings.ToLower(ext)); t != "" && len(t) <= envelope.MaxContentType {
			if strings.HasPrefix(t, "text/") && !strings.Contains(t, "charset") {
				t += "; charset=utf-8"
			}
			return t
		}
	}
	if utf8.Valid(b) {
		return envelope.TextType
	}
	return http.DetectContentType(b)
}

// Received is decrypted content as returned to the CLI and MCP: text inline,
// anything else only as bytes for SaveContent.
type Received struct {
	ContentType string `json:"content_type"`
	Filename    string `json:"filename,omitempty"`
	Size        int    `json:"size"`
	IsText      bool   `json:"is_text"`
	Content     string `json:"content,omitempty"` // only when IsText
	SavedTo     string `json:"saved_to,omitempty"`
	Data        []byte `json:"-"`
}

func received(p *envelope.Payload) Received {
	r := Received{ContentType: p.ContentType, Filename: p.Filename, Size: len(p.Content), IsText: p.IsText(), Data: p.Content}
	if r.IsText {
		r.Content = string(p.Content)
	}
	return r
}

// ErrBinary is returned when binary content would be printed.
var ErrBinary = errors.New("binary content")

// BinaryError explains how to save binary content.
func (r *Received) BinaryError() error {
	name := ""
	if r.Filename != "" {
		name = ", " + r.Filename
	}
	return fmt.Errorf("%w (%s%s, %d bytes): save it with -o <path or directory>", ErrBinary, r.ContentType, name, r.Size)
}

// Save writes the content to out. If out is an existing directory, or ends
// with a path separator, the file goes there under the sender's file name
// (or "acs-download"). An existing file is only replaced with force.
func (r *Received) Save(out string, force bool) error {
	path := out
	if st, err := os.Stat(out); err == nil && st.IsDir() || strings.HasSuffix(out, "/") || strings.HasSuffix(out, string(filepath.Separator)) {
		name := r.Filename
		// Filenames were validated when the message was opened; check again
		// because this one becomes a path.
		if name == "" || envelope.CheckFilename(name) != nil || strings.HasPrefix(name, ".") {
			name = "acs-download"
		}
		if err := os.MkdirAll(out, 0o700); err != nil {
			return err
		}
		path = filepath.Join(out, name)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s already exists: use --force to replace it", path)
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(r.Data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	r.SavedTo = path
	r.Content = "" // saved, not repeated in the output
	return nil
}
