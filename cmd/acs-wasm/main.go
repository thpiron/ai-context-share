//go:build js && wasm

// Command acs-wasm is the browser decryptor used by the share page. It is
// compiled to WebAssembly and exposes one function to JavaScript:
//
//	acsDecrypt(key: string, ciphertextBase64: string) -> {data: Uint8Array} | {error: string}
//
// The key comes from the URL fragment and never leaves the browser.
package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"syscall/js"

	"filippo.io/age"
)

func decrypt(key, ctB64 string) ([]byte, error) {
	id, err := age.ParseX25519Identity(key)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(ct), id)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func main() {
	js.Global().Set("acsDecrypt", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 2 || args[0].Type() != js.TypeString || args[1].Type() != js.TypeString {
			return map[string]any{"error": "acsDecrypt(key, ciphertextBase64)"}
		}
		pt, err := decrypt(args[0].String(), args[1].String())
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		out := js.Global().Get("Uint8Array").New(len(pt))
		js.CopyBytesToJS(out, pt)
		return map[string]any{"data": out}
	}))
	select {}
}
