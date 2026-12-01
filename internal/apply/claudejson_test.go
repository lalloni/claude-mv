package apply

import (
	"strings"
	"testing"

	"claude-mv/internal/plan"
)

func TestRekeyProjectsRefusesAmbiguousInput(t *testing.T) {
	mv := []plan.KeyMove{{From: "/a", To: "/b"}}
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
		if _, err := rekeyProjects([]byte(in), mv); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", in, err, want)
		}
	}
}

func TestRekeyProjectsReplacesOnlyKeyBytes(t *testing.T) {
	in := "{\"x\":\"/a\",\n \"projects\" : { \"/a\" :{\"k\":\"/a\"}, \"/a/b\":1,\"/c\":2 } }\n"
	out, err := rekeyProjects([]byte(in), []plan.KeyMove{{From: "/a", To: "/n\"q"}, {From: "/a/b", To: "/n/b"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"x\":\"/a\",\n \"projects\" : { \"/n\\\"q\" :{\"k\":\"/a\"}, \"/n/b\":1,\"/c\":2 } }\n"
	if string(out) != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
}
