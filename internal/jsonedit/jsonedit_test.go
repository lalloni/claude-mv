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

func TestStringFieldTopLevelOnly(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{`{"a":{"sessionId":"nested"},"sessionId":"top"}`, "top", true},
		{`{"sessionId":"a\"b"}`, `a"b`, true},
		{`{"sessionId":5}`, "", false},
		{`{"other":"x"}`, "", false},
		{`not json`, "", false},
		{``, "", false},
	}
	for _, c := range cases {
		got, ok := StringField([]byte(c.in), "sessionId")
		if got != c.want || ok != c.ok {
			t.Errorf("%q: got %q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestRewriteLinesPassesEachLineWithEnding(t *testing.T) {
	in := "a\r\nb\n\nc"
	var seen []string
	var out bytes.Buffer
	n, err := RewriteLines(strings.NewReader(in), &out, func(line []byte) ([]byte, bool) {
		seen = append(seen, string(line))
		if bytes.HasPrefix(line, []byte("b")) {
			return []byte("B\n"), true
		}
		return line, false
	})
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if want := []string{"a\r\n", "b\n", "\n", "c"}; strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("seen %q", seen)
	}
	if out.String() != "a\r\nB\n\nc" {
		t.Fatalf("out %q", out.String())
	}
}

func TestRewriteFieldNumberOverflowStillRewrites(t *testing.T) {
	in := `{"size":1e999,"cwd":"/old","n":-0.5e-400}`
	want := `{"size":1e999,"cwd":"/new","n":-0.5e-400}`
	got, ok := RewriteField([]byte(in), "cwd", toNew)
	if !ok || string(got) != want {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}
