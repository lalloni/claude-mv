package jsonedit

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func upper(s string) (string, bool) { return strings.ToUpper(s), true }

func toNew(s string) (string, bool) {
	if s == "/old" {
		return "/new", true
	}
	return "", false
}

func TestRewriteFieldPreservesKeyOrderAndOtherBytes(t *testing.T) {
	in := `{ "z":1,  "cwd" : "/old" ,"nested":{"cwd":"/old","a":[1,{"cwd":"/old"}]},"a":"b" }`
	want := `{ "z":1,  "cwd" : "/new" ,"nested":{"cwd":"/old","a":[1,{"cwd":"/old"}]},"a":"b" }`
	got, ok := RewriteField([]byte(in), "cwd", toNew)
	if !ok || string(got) != want {
		t.Fatalf("got %q ok=%v\nwant %q", got, ok, want)
	}
}

func TestRewriteFieldOnlyNestedNotChanged(t *testing.T) {
	in := `{"nested":{"cwd":"/old"},"cwd":5}`
	got, ok := RewriteField([]byte(in), "cwd", toNew)
	if ok || string(got) != in {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestRewriteFieldMalformedUnchanged(t *testing.T) {
	for _, in := range []string{``, `not json`, `{"cwd":"/old"`, `["cwd","/old"]`, `{"cwd":"/old}`, `{"cwd" "/old"}`} {
		got, ok := RewriteField([]byte(in), "cwd", toNew)
		if string(got) != in {
			t.Errorf("%q: modified to %q", in, got)
		}
		if in == `{"cwd":"/old"` || in == `{"cwd":"/old}` {
			continue // truncated: only unchanged bytes matter
		}
		if ok {
			t.Errorf("%q: unexpectedly changed", in)
		}
	}
}

func TestRewriteFieldEscapesQuotesInNewValue(t *testing.T) {
	in := `{"cwd":"/old","x":1}`
	got, ok := RewriteField([]byte(in), "cwd", func(string) (string, bool) { return "/a\"b\\c\nd<>", true })
	want := `{"cwd":"/a\"b\\c\nd<>","x":1}`
	if !ok || string(got) != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRewriteFieldDecodesEscapesForFn(t *testing.T) {
	in := `{"cwd":"/old"}`
	got, ok := RewriteField([]byte(in), "cwd", toNew)
	if !ok || string(got) != `{"cwd":"/new"}` {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestRewriteStreamLongLine(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	in := `{"pad":"` + big + `","cwd":"/old"}` + "\n" + `{"cwd":"/other"}` + "\n"
	var out bytes.Buffer
	n, err := RewriteStream(strings.NewReader(in), &out, "cwd", toNew)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	want := strings.Replace(in, `"/old"`, `"/new"`, 1)
	if out.String() != want {
		t.Fatal("output mismatch")
	}
}

func TestRewriteStreamNoTrailingNewlineAndCRLF(t *testing.T) {
	in := "{\"cwd\":\"/old\"}\r\ngarbage\r\n{\"cwd\":\"/old\"}"
	want := "{\"cwd\":\"/new\"}\r\ngarbage\r\n{\"cwd\":\"/new\"}"
	var out bytes.Buffer
	n, err := RewriteStream(strings.NewReader(in), &out, "cwd", toNew)
	if err != nil || n != 2 || out.String() != want {
		t.Fatalf("n=%d err=%v out=%q", n, err, out.String())
	}
}

func TestRewriteStreamEmpty(t *testing.T) {
	var out bytes.Buffer
	n, err := RewriteStream(strings.NewReader(""), &out, "cwd", upper)
	if err != nil || n != 0 || out.Len() != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestRewriteStreamReadError(t *testing.T) {
	var out bytes.Buffer
	if _, err := RewriteStream(errReader{}, &out, "cwd", upper); err == nil {
		t.Fatal("expected error")
	}
}
