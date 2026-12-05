//go:build js && wasm

// Command acs-wasm is the browser side of link shares, used by the share page
// (/s/<id>) and the new-share page (/new). It is compiled to WebAssembly and
// exposes two functions to JavaScript:
//
//	acsOpen(key: string, ciphertextBase64: string)
//	  -> {data: Uint8Array, content_type, filename, is_text} | {error: string}
//	acsSeal(data: Uint8Array, contentType: string, filename: string)
//	  -> {ciphertext: string (base64), key: string} | {error: string}
//
// Keys are made and used in the browser and travel only in URL fragments,
// which browsers never send to the server.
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

// seal encrypts a link share to a new key, exactly as `acs share` does.
func seal(data []byte, contentType, filename string) (ct, key string, err error) {
	k, err := envelope.NewLinkKey()
	if err != nil {
		return "", "", err
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	b, err := envelope.SealPayload(envelope.Payload{ContentType: contentType, Filename: filename, Content: data}, k.Recipient())
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(b), k.String(), nil
}

func main() {
	js.Global().Set("acsSeal", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 3 || args[0].Type() != js.TypeObject || args[1].Type() != js.TypeString || args[2].Type() != js.TypeString {
			return map[string]any{"error": "acsSeal(data, contentType, filename)"}
		}
		data := make([]byte, args[0].Get("length").Int())
		js.CopyBytesToGo(data, args[0])
		ct, key, err := seal(data, args[1].String(), args[2].String())
		if err != nil {
			return map[string]any{"error": strings.TrimPrefix(err.Error(), "envelope: ")}
		}
		return map[string]any{"ciphertext": ct, "key": key}
	}))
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
