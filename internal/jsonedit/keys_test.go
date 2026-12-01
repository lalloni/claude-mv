package jsonedit

import (
	"strings"
	"testing"
)

func TestRenameKeysRefusesAmbiguousInput(t *testing.T) {
	mv := map[string]string{"/a": "/b"}
	cases := map[string]string{
		`[]`:                                   "not a JSON object",
		`{"projects":[]}`:                      "not an object",
		`{"projects":{"/a":{}},"projects":{}}`: "duplicate",
		`{"projects":{"/a":{},"/a":{}}}`:       "appears 2 times",
		`{"projects":{}}`:                      "appears 0 times",
		`{"projects":{"/a":{},"/b":{}}}`:       "already exists",
		`{"projects":{"/a":{}}} x`:             "trailing data",
	}
	for in, want := range cases {
		if _, err := RenameKeys([]byte(in), "projects", mv); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", in, err, want)
		}
	}
}

func TestRenameKeysReplacesOnlyKeyBytes(t *testing.T) {
	in := "{\"x\":\"/a\",\"big\":1e999,\n \"projects\" : { \"/a\" :{\"k\":\"/a\"}, \"/a/b\":1,\"/c\":2 } }\n"
	out, err := RenameKeys([]byte(in), "projects", map[string]string{"/a": "/n\"q", "/a/b": "/n/b"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"x\":\"/a\",\"big\":1e999,\n \"projects\" : { \"/n\\\"q\" :{\"k\":\"/a\"}, \"/n/b\":1,\"/c\":2 } }\n"
	if string(out) != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
	back, err := RenameKeys(out, "projects", map[string]string{"/n\"q": "/a", "/n/b": "/a/b"})
	if err != nil || string(back) != in {
		t.Fatalf("reverse: %q %v", back, err)
	}
}

func TestMemberKeysCountsDuplicatesAndMissing(t *testing.T) {
	got, err := MemberKeys([]byte(`{"projects":{"/a":1,"/a":2,"/b":3}}`), "projects")
	if err != nil || got["/a"] != 2 || got["/b"] != 1 {
		t.Fatalf("%v %v", got, err)
	}
	got, err = MemberKeys([]byte(`{"other":1}`), "projects")
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}
