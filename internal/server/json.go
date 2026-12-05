package server

import (
	"bytes"
	"encoding/json"

	"github.com/gin-gonic/gin/binding"
)

// decodeJSON decodes and validates a body that was already read.
func decodeJSON(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(v); err != nil {
		return err
	}
	return binding.Validator.ValidateStruct(v)
}
