// Package jsonedit rewrites a single top-level string field of JSON lines
// while leaving every other byte untouched, and writes files atomically.
package jsonedit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// RewriteField replaces the value of the top-level string member field of the
// JSON object in line when fn returns (new, true). Only the bytes of that
// string value change. Malformed or non-matching lines are returned as-is
// with false.
func RewriteField(line []byte, field string, fn func(string) (string, bool)) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber() // numbers beyond float64 range must not abort the scan
	tok, err := dec.Token()
	if d, ok := tok.(json.Delim); err != nil || !ok || d != '{' {
		return line, false
	}
	depth := 1
	expectKey := true
	var key string
	var keyEnd int64
	for {
		tok, err := dec.Token()
		if err != nil {
			return line, false
		}
		if depth == 1 && expectKey {
			if d, ok := tok.(json.Delim); ok && d == '}' {
				return line, false
			}
			k, ok := tok.(string)
			if !ok {
				return line, false
			}
			key, keyEnd = k, dec.InputOffset()
			expectKey = false
			continue
		}
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
				if depth == 1 {
					expectKey = true
				}
			}
		case string:
			if depth == 1 && key == field {
				end := int(dec.InputOffset())
				start := int(keyEnd)
				for start < end && line[start] != '"' {
					start++
				}
				nv, ok := fn(v)
				if !ok {
					return line, false
				}
				// Confirm the whole line is well-formed before editing.
				if !validRest(dec) {
					return line, false
				}
				enc, err := encodeString(nv)
				if err != nil {
					return line, false
				}
				out := make([]byte, 0, len(line)-(end-start)+len(enc))
				out = append(out, line[:start]...)
				out = append(out, enc...)
				out = append(out, line[end:]...)
				return out, true
			}
			if depth == 1 {
				expectKey = true
			}
		default:
			if depth == 1 {
				expectKey = true
			}
		}
	}
}

// validRest consumes the remainder of the object, reporting whether it is
// well-formed.
func validRest(dec *json.Decoder) bool {
	// Tokens already read are at depth 1 (the matched value was a scalar),
	// so the remaining tokens end at the closing brace of the object.
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
	}
	return true
}

func encodeString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// RewriteStream applies RewriteField to every line of r, writing the result to
// w. Line endings (including CRLF) and a missing final newline are preserved.
// There is no line-length limit. It returns the number of changed lines.
func RewriteStream(r io.Reader, w io.Writer, field string, fn func(string) (string, bool)) (changed int, err error) {
	return RewriteLines(r, w, func(line []byte) ([]byte, bool) {
		return RewriteField(line, field, fn)
	})
}

// RewriteLines passes every line of r (including its line ending, if any) to
// fn and writes what fn returns to w. There is no line-length limit. It
// returns the number of lines for which fn reported a change.
func RewriteLines(r io.Reader, w io.Writer, fn func(line []byte) ([]byte, bool)) (changed int, err error) {
	br := bufio.NewReader(r)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			out, ok := fn(line)
			if ok {
				changed++
			}
			if _, werr := w.Write(out); werr != nil {
				return changed, werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return changed, nil
			}
			return changed, rerr
		}
	}
}

// StringField returns the value of the top-level string member field of the
// JSON object in line. It reports false when the member is absent, is not a
// string, or the line is not a JSON object. Bytes after the member are not
// validated, so a truncated line may still yield a value.
func StringField(line []byte, field string) (val string, ok bool) {
	RewriteField(line, field, func(v string) (string, bool) {
		val, ok = v, true
		return v, false
	})
	return val, ok
}
