package envelope

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"

	"filippo.io/age"
)

// The plaintext of a link share or an inbox message is
//
//	<header JSON>\n<content bytes>
//
// The header is at most MaxHeader bytes. JSON escapes newlines, so the first
// newline always ends it, and the content needs no encoding.
const MaxHeader = 4096

// TextType is the content type of plain text.
const TextType = "text/plain; charset=utf-8"

// Limits on the text fields of a header, in bytes.
const (
	MaxName        = 64
	MaxSubject     = 200
	MaxFilename    = 255
	MaxContentType = 100
)

// Payload is content with its declared type and, optionally, a file name.
type Payload struct {
	ContentType string
	Filename    string
	Content     []byte
}

// IsText reports whether the content can be shown as text: a textual type
// and valid UTF-8.
func (p *Payload) IsText() bool { return IsTextType(p.ContentType) && utf8.Valid(p.Content) }

// IsTextType reports whether a content type is textual.
func IsTextType(ct string) bool {
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
		return false
	}
	switch {
	case strings.HasPrefix(mt, "text/"), strings.HasSuffix(mt, "+json"), strings.HasSuffix(mt, "+xml"):
		return true
	}
	switch mt {
	case "application/json", "application/xml", "application/yaml", "application/x-yaml",
		"application/javascript", "application/x-sh", "application/toml", "application/sql":
		return true
	}
	return false
}

type linkHeader struct {
	V           int    `json:"v"`
	ContentType string `json:"content_type"`
	Filename    string `json:"filename,omitempty"`
}

// SealPayload encrypts a link share.
func SealPayload(p Payload, recipient age.Recipient) ([]byte, error) {
	h := linkHeader{V: 1, ContentType: p.ContentType, Filename: p.Filename}
	if err := checkFile(h.ContentType, h.Filename); err != nil {
		return nil, err
	}
	pt, err := frame(h, p.Content)
	if err != nil {
		return nil, err
	}
	return Encrypt(pt, recipient)
}

// OpenPayload decrypts a link share.
func OpenPayload(ciphertext []byte, identity age.Identity) (*Payload, error) {
	pt, err := Decrypt(ciphertext, identity)
	if err != nil {
		return nil, fmt.Errorf("envelope: decrypt: %w", err)
	}
	var h linkHeader
	content, err := unframe(pt, &h)
	if err != nil {
		return nil, err
	}
	if h.V != 1 {
		return nil, fmt.Errorf("envelope: unsupported share version %d", h.V)
	}
	if err := checkFile(h.ContentType, h.Filename); err != nil {
		return nil, err
	}
	return &Payload{ContentType: h.ContentType, Filename: h.Filename, Content: content}, nil
}

func frame(header any, content []byte) ([]byte, error) {
	h, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	if len(h) > MaxHeader {
		return nil, errors.New("envelope: header too large")
	}
	out := make([]byte, 0, len(h)+1+len(content))
	return append(append(append(out, h...), '\n'), content...), nil
}

func unframe(pt []byte, header any) ([]byte, error) {
	i := bytes.IndexByte(pt[:min(len(pt), MaxHeader+1)], '\n')
	if i < 0 {
		return nil, errors.New("envelope: malformed payload: no header")
	}
	dec := json.NewDecoder(bytes.NewReader(pt[:i]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(header); err != nil {
		return nil, fmt.Errorf("envelope: malformed header: %w", err)
	}
	return pt[i+1:], nil
}

// --- validation of header fields ---

// CheckText validates a free-text header field: valid UTF-8, at most max
// bytes, and no control or bidirectional-override characters. Without
// control characters, no field can contain the newline that separates the
// signed fields, and no name can hide or reorder text on a terminal.
func CheckText(field, s string, max int) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("envelope: %s is not valid UTF-8", field)
	}
	if len(s) > max {
		return fmt.Errorf("envelope: %s is longer than %d bytes", field, max)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f {
			return fmt.Errorf("envelope: %s contains a control character", field)
		}
	}
	return nil
}

// CheckFilename validates a file name: a base name, with no path.
func CheckFilename(name string) error {
	if name == "" {
		return nil
	}
	if err := CheckText("filename", name, MaxFilename); err != nil {
		return err
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\:`) {
		return fmt.Errorf("envelope: filename %q is not a plain file name", name)
	}
	return nil
}

func checkFile(contentType, filename string) error {
	if contentType == "" {
		return errors.New("envelope: missing content type")
	}
	if err := CheckText("content type", contentType, MaxContentType); err != nil {
		return err
	}
	if _, _, err := mime.ParseMediaType(contentType); err != nil {
		return fmt.Errorf("envelope: bad content type %q", contentType)
	}
	return CheckFilename(filename)
}

// NewID returns a random 128-bit id, in the same alphabet and length as an
// agent id.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return strings.ToLower(b32.EncodeToString(b[:]))[:26]
}
