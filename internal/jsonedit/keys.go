package jsonedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
)

type keySpan struct {
	start, end int // byte range of the key's string token
	key        string
}

// scanMember finds the object stored under the top-level key member of doc
// and returns the byte ranges of its keys. A missing member yields no keys.
func scanMember(doc []byte, member string) ([]keySpan, error) {
	var spans []keySpan
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	found := false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		if key != member {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if found {
			return nil, fmt.Errorf("duplicate %q member", member)
		}
		found = true
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return nil, fmt.Errorf("%q is not an object", member)
		}
		for dec.More() {
			off := int(dec.InputOffset())
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := t.(string)
			if !ok {
				return nil, fmt.Errorf("malformed %q object", member)
			}
			end := int(dec.InputOffset())
			q := bytes.IndexByte(doc[off:end], '"')
			if q < 0 {
				return nil, fmt.Errorf("malformed %q key", member)
			}
			spans = append(spans, keySpan{off + q, end, k})
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil { // closing '}' of member
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the JSON object")
	}
	return spans, nil
}

// MemberKeys counts the keys of the object under the top-level key member
// of doc (duplicates counted). A missing member yields an empty map.
func MemberKeys(doc []byte, member string) (map[string]int, error) {
	spans, err := scanMember(doc, member)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, s := range spans {
		count[s.key]++
	}
	return count, nil
}

// RenameKeys renames keys of the object under the top-level key member of
// doc (renames maps old key to new key). Only the bytes of each renamed key
// string change: every other member, every value, key order and formatting
// are preserved exactly. Each old key must be present exactly once and each
// new key absent.
func RenameKeys(doc []byte, member string, renames map[string]string) ([]byte, error) {
	spans, err := scanMember(doc, member)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, s := range spans {
		count[s.key]++
	}
	olds := make([]string, 0, len(renames))
	for k := range renames {
		olds = append(olds, k)
	}
	sort.Strings(olds)
	for _, from := range olds {
		if count[from] != 1 {
			return nil, fmt.Errorf("%s key %s appears %d times, want once", member, from, count[from])
		}
		if to := renames[from]; count[to] != 0 {
			return nil, fmt.Errorf("%s key %s already exists", member, to)
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out bytes.Buffer
	last := 0
	for _, s := range spans {
		nk, ok := renames[s.key]
		if !ok {
			continue
		}
		enc, err := encodeString(nk)
		if err != nil {
			return nil, err
		}
		out.Write(doc[last:s.start])
		out.Write(enc)
		last = s.end
	}
	out.Write(doc[last:])
	got, err := MemberKeys(out.Bytes(), member)
	if err != nil {
		return nil, err
	}
	for from, to := range renames {
		if got[to] != 1 || got[from] != 0 {
			return nil, fmt.Errorf("%s key %s was not renamed to %s", member, from, to)
		}
	}
	return out.Bytes(), nil
}
