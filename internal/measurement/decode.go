package measurement

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// maxDepth bounds nesting while decoding. The contract nests five levels at
// most (object → series → entry → points → point), so anything deeper is
// already a structural defect and is not worth decoding.
const maxDepth = 8

var (
	errDuplicateKey = errors.New("duplicate object key")
	errTooDeep      = errors.New("nesting exceeds the measurements contract")
	errMalformed    = errors.New("malformed measurements value")
)

// decodeStrict decodes one JSON value into maps, slices, strings, booleans,
// nil and json.Number. encoding/json would keep the last of two equal object
// keys and would fail a whole struct decode on one out-of-range number, so the
// value is walked token by token instead: a repeated key is an error, and
// numbers stay literals for the validator to judge one by one.
func decodeStrict(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errMalformed
	}
	return value, nil
}

func decodeValue(decoder *json.Decoder, depth int) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, isDelim := token.(json.Delim)
	if !isDelim {
		return token, nil
	}
	if depth >= maxDepth {
		return nil, errTooDeep
	}
	if delim == '{' {
		return decodeObject(decoder, depth+1)
	}
	return decodeArray(decoder, depth+1)
}

func decodeObject(decoder *json.Decoder, depth int) (map[string]any, error) {
	object := make(map[string]any)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, errMalformed
		}
		if _, exists := object[key]; exists {
			return nil, errDuplicateKey
		}
		value, err := decodeValue(decoder, depth)
		if err != nil {
			return nil, err
		}
		object[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return object, nil
}

func decodeArray(decoder *json.Decoder, depth int) ([]any, error) {
	items := make([]any, 0)
	for decoder.More() {
		value, err := decodeValue(decoder, depth)
		if err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return items, nil
}

func decodeErrorCode(err error) string {
	switch {
	case errors.Is(err, errDuplicateKey):
		return CodeDuplicateKey
	case errors.Is(err, errTooDeep):
		return CodeInvalidStructure
	default:
		return CodeInvalidJSON
	}
}
