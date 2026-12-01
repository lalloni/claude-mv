package cli

import (
	"bytes"
	"strings"
	"testing"
)

func run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	env := Env{Home: "/tmp/h", IsTTY: func() bool { return false }, Version: "v1.2.3"}
	code := Run(args, strings.NewReader(""), &out, &errb, env)
	return code, out.String(), errb.String()
}

func TestRunVersionPrintsVersion(t *testing.T) {
	code, out, _ := run("version")
	if code != 0 || out != "claude-mv v1.2.3\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestRunUnknownCommandExits2(t *testing.T) {
	code, _, errs := run("bogus")
	if code != 2 || errs == "" {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestRunHelpExits0(t *testing.T) {
	code, out, _ := run("help")
	if code != 0 || !strings.Contains(out, "Usage") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}
