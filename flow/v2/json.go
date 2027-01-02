package flowv2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf16"
)

// JSON allows escaped surrogate pairs which are not YAML escapes. Read
// tokens directly to retain duplicate keys and avoid float64 conversions.
func jsonDocument(raw []byte) (object, error) {
	if !json.Valid(raw) || !pairedEscapes(raw) {
		return nil, invalid("document", "invalid JSON or Unicode escape")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := jsonValue(dec, 0)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(object)
	if !ok {
		return nil, invalid("document", "expected mapping")
	}
	return obj, nil
}

// encoding/json silently replaces lone surrogates with U+FFFD. Avoid
// giving an invalid document the same identity as a valid one.
// The caller has already checked JSON syntax.
func pairedEscapes(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		a, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if !utf16.IsSurrogate(rune(a)) {
			continue
		}
		if !bytes.HasPrefix(raw[i+1:], []byte("\\u")) {
			return false
		}
		b, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if utf16.DecodeRune(rune(a), rune(b)) == '\uFFFD' {
			return false
		}
		i += 6
	}
	return true
}

func jsonValue(dec *json.Decoder, depth int) (any, error) {
	fail := func(reason string) (any, error) {
		return nil, invalid(fmt.Sprintf("byte %d", dec.InputOffset()), reason)
	}
	if depth > 32 {
		return fail("excessive depth")
	}
	token, err := dec.Token()
	if err != nil {
		return fail("invalid token")
	}
	switch t := token.(type) {
	case bool, string:
		return t, nil
	case json.Number:
		i, e := t.Int64()
		if e != nil || strconv.FormatInt(i, 10) != t.String() {
			return fail("expected decimal int64")
		}
		return i, nil
	case json.Delim:
		switch t {
		case '{':
			obj := object{}
			for dec.More() {
				k, e := dec.Token()
				key, ok := k.(string)
				if e != nil || !ok {
					return fail("invalid key")
				}
				if _, found := obj[key]; found {
					return fail("duplicate key")
				}
				val, e := jsonValue(dec, depth+1)
				if e != nil {
					return nil, e
				}
				obj[key] = val
			}
			_, err = dec.Token()
			return obj, err
		case '[':
			var seq []any
			for dec.More() {
				val, e := jsonValue(dec, depth+1)
				if e != nil {
					return nil, e
				}
				seq = append(seq, val)
			}
			_, err = dec.Token()
			return seq, err
		}
	}
	return fail("expected object, array, string, boolean or integer")
}
