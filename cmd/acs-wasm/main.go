//go:build js && wasm

// Command acs-wasm is the browser decryptor used by the share page. It is
// compiled to WebAssembly and exposes one function to JavaScript:
//
//	acsOpen(key: string, ciphertextBase64: string)
//	  -> {data: Uint8Array, content_type: string, filename: string} | {error: string}
//
// The key comes from the URL fragment and never leaves the browser.
package main

import (
	"encoding/base64"
	"strings"
	"syscall/js"

	"filippo.io/age"

	"github.com/thpiron/ai-context-share/internal/envelope"
)

func open(key, ctB64 string) (*envelope.Payload, error) {
	id, err := age.ParseX25519Identity(key)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil {
		return nil, err
	}
	return envelope.OpenPayload(ct, id)
}

func main() {
	js.Global().Set("acsOpen", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 2 || args[0].Type() != js.TypeString || args[1].Type() != js.TypeString {
			return map[string]any{"error": "acsOpen(key, ciphertextBase64)"}
		}
		p, err := open(args[0].String(), args[1].String())
		if err != nil {
			return map[string]any{"error": strings.TrimPrefix(err.Error(), "envelope: ")}
		}
		out := js.Global().Get("Uint8Array").New(len(p.Content))
		js.CopyBytesToJS(out, p.Content)
		return map[string]any{"data": out, "content_type": p.ContentType, "filename": p.Filename, "is_text": p.IsText()}
	}))
	select {}
}
