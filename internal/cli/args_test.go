package cli

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

var testSpecs = []flagSpec{
	{Name: "from-dir", Kind: kindOptValue},
	{Name: "to-dir", Kind: kindOptValue},
	{Name: "session", Kind: kindOptValue, Repeatable: true},
	{Name: "grep", Kind: kindValue},
	{Name: "json", Kind: kindBool},
	{Name: "apply", Kind: kindBool},
}

func mustUsage(t *testing.T, err error) *usageError {
	t.Helper()
	var ue *usageError
	if !errors.As(err, &ue) {
		t.Fatalf("want *usageError, got %T %v", err, err)
	}
	return ue
}

func TestParseBareAtEnd(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--json", "--to-dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Has("to-dir") || !p.Bare("to-dir") {
		t.Fatalf("to-dir should be present and bare")
	}
	if _, ok := p.Value("to-dir"); ok {
		t.Fatal("bare flag has no value")
	}
}

func TestParseBareBeforeFlag(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--to-dir", "--json", "--from-dir", "/a"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Bare("to-dir") || !p.Flag("json") {
		t.Fatal("to-dir bare and json set expected")
	}
	if v, ok := p.Value("from-dir"); !ok || v != "/a" {
		t.Fatalf("from-dir = %q %v", v, ok)
	}
}

func TestParseBareWithEmptyEquals(t *testing.T) {
	_, err := parseFlags(testSpecs, []string{"--to-dir=", "/x"})
	ue := mustUsage(t, err)
	if ue.Msg != `unexpected argument "/x"` || ue.Hint != "use --from-dir/--to-dir/--session" {
		t.Fatalf("a positional after a bare flag must be rejected: %+v", ue)
	}
	for _, args := range [][]string{{"--to-dir="}, {"--session="}} {
		p, err := parseFlags(testSpecs, args)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(args[0][2:], "=")
		if !p.Has(name) || !p.Bare(name) || len(p.Values(name)) != 0 {
			t.Fatalf("%v: empty = value is bare", args)
		}
	}
}

func TestParseEmptyStringArgumentIsBareAndConsumed(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--to-dir", "", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Bare("to-dir") || !p.Flag("json") {
		t.Fatal("--to-dir \"\" is bare and the empty argument is consumed")
	}
	if _, ok := p.Value("to-dir"); ok {
		t.Fatal("bare flag has no value")
	}
	p, err = parseFlags(testSpecs, []string{"--to-dir", ""})
	if err != nil || !p.Bare("to-dir") {
		t.Fatalf("at end: err=%v", err)
	}
}

func TestParseValueContainingEquals(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--from-dir=a=b"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := p.Value("from-dir"); !ok || v != "a=b" {
		t.Fatalf("from-dir = %q %v", v, ok)
	}
}

func TestParseRepeatedSessionMixedForms(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--session=1", "--session", "2"})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Value("session"); v != "2" {
		t.Fatalf("last value = %q", v)
	}
	if got := p.Values("session"); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Fatalf("values = %v", got)
	}
	if p.Bare("session") {
		t.Fatal("no bare occurrence")
	}
}

func TestParseFirstErrorWins(t *testing.T) {
	_, err := parseFlags(testSpecs, []string{"--bogus", "-h"})
	if ue := mustUsage(t, err); ue.Msg != "unknown flag --bogus" {
		t.Fatalf("msg = %q", ue.Msg)
	}
	if _, err := parseFlags(testSpecs, []string{"-h", "--bogus"}); err != errHelp {
		t.Fatalf("err = %v", err)
	}
}

func TestParseSingleDashHelpOnlyExactH(t *testing.T) {
	if _, err := parseFlags(testSpecs, []string{"-h"}); err != errHelp {
		t.Fatalf("-h: err = %v", err)
	}
	for _, a := range []string{"-help", "-hx", "-h=1"} {
		_, err := parseFlags(testSpecs, []string{a})
		ue := mustUsage(t, err)
		if ue.Msg != fmt.Sprintf("unknown flag %q (flags use two dashes)", a) {
			t.Fatalf("%s: msg = %q", a, ue.Msg)
		}
	}
}

func TestUsageErrorFull(t *testing.T) {
	e := &usageError{Msg: "unexpected argument \"x\"", Hint: "use --from-dir/--to-dir/--session"}
	if got := e.Full(); got != "unexpected argument \"x\"\nuse --from-dir/--to-dir/--session" {
		t.Fatalf("Full = %q", got)
	}
	if e.Error() != e.Msg {
		t.Fatalf("Error = %q, want Msg only", e.Error())
	}
	if got := (&usageError{Msg: "m"}).Full(); got != "m" {
		t.Fatalf("Full without hint = %q", got)
	}
}

func TestParseValueThenFlag(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--from-dir", "/a b", "--apply"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := p.Value("from-dir"); !ok || v != "/a b" || p.Bare("from-dir") {
		t.Fatalf("got %q %v bare=%v", v, ok, p.Bare("from-dir"))
	}
	if !p.Flag("apply") {
		t.Fatal("apply missing")
	}
}

func TestParseValueStartingWithDashNeedsEquals(t *testing.T) {
	_, err := parseFlags(testSpecs, []string{"--to-dir", "-x"})
	ue := mustUsage(t, err)
	if !strings.Contains(ue.Msg, "-x") {
		t.Fatalf("msg should name -x: %q", ue.Msg)
	}
	p, err := parseFlags(testSpecs, []string{"--to-dir=-x"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := p.Value("to-dir"); !ok || v != "-x" || p.Bare("to-dir") {
		t.Fatalf("got %q %v", v, ok)
	}
}

func TestParseRepeatableSession(t *testing.T) {
	p, err := parseFlags(testSpecs, []string{"--session", "a", "--session", "--session=b", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Values("session"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("values = %v", got)
	}
	if !p.Bare("session") {
		t.Fatal("a bare occurrence exists")
	}
	if v, _ := p.Value("session"); v != "b" {
		t.Fatalf("last value = %q", v)
	}
	q, err := parseFlags(testSpecs, []string{"--session", "a"})
	if err != nil {
		t.Fatal(err)
	}
	if q.Bare("session") {
		t.Fatal("no bare occurrence")
	}
}

func TestParseDuplicateNonRepeatable(t *testing.T) {
	for _, args := range [][]string{
		{"--to-dir", "a", "--to-dir", "b"},
		{"--json", "--json"},
		{"--to-dir", "--to-dir=b"},
	} {
		_, err := parseFlags(testSpecs, args)
		ue := mustUsage(t, err)
		want := "--to-dir given more than once"
		if args[0] == "--json" {
			want = "--json given more than once"
		}
		if ue.Msg != want {
			t.Fatalf("%v: msg = %q, want %q", args, ue.Msg, want)
		}
	}
}

func TestParseUnknownFlag(t *testing.T) {
	_, err := parseFlags(testSpecs, []string{"--nope"})
	if ue := mustUsage(t, err); !strings.Contains(ue.Msg, "--nope") {
		t.Fatalf("msg = %q", ue.Msg)
	}
	_, err = parseFlags(testSpecs, []string{"--nope=1"})
	mustUsage(t, err)
}

func TestParseSingleDashLongFlag(t *testing.T) {
	for _, a := range []string{"-session", "-json", "-s", "-"} {
		_, err := parseFlags(testSpecs, []string{a})
		mustUsage(t, err)
	}
	_, err := parseFlags(testSpecs, []string{"-session=a"})
	mustUsage(t, err)
}

func TestParseBooleanWithValueRejected(t *testing.T) {
	for a, want := range map[string]string{
		"--json=false": "--json takes no value",
		"--json=true":  "--json takes no value",
		"--apply=":     "--apply takes no value",
	} {
		_, err := parseFlags(testSpecs, []string{a})
		if ue := mustUsage(t, err); ue.Msg != want {
			t.Fatalf("%s: msg = %q, want %q", a, ue.Msg, want)
		}
	}
}

func TestParsePositionalRejectedWithHint(t *testing.T) {
	for _, args := range [][]string{{"foo"}, {"--json", "foo"}, {"--to-dir", "a", "b"}} {
		_, err := parseFlags(testSpecs, args)
		ue := mustUsage(t, err)
		if !strings.HasPrefix(ue.Msg, "unexpected argument ") || ue.Hint != "use --from-dir/--to-dir/--session" {
			t.Fatalf("%v: %+v", args, ue)
		}
	}
	_, err := parseFlags(testSpecs, []string{"foo"})
	if ue := mustUsage(t, err); ue.Msg != `unexpected argument "foo"` {
		t.Fatalf("msg = %q", ue.Msg)
	}
}

func TestParsePickRemovedHint(t *testing.T) {
	for _, a := range []string{"--pick", "--pick=x"} {
		_, err := parseFlags(testSpecs, []string{a})
		ue := mustUsage(t, err)
		if ue.Hint != "use --session without a value" {
			t.Fatalf("%s hint = %q", a, ue.Hint)
		}
	}
}

func TestParseHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"--json", "--help"}, {"--to-dir", "-h"}} {
		if _, err := parseFlags(testSpecs, args); err != errHelp {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
}

func TestParseAnyOrder(t *testing.T) {
	a, err := parseFlags(testSpecs, []string{"--json", "--from-dir", "/a", "--session", "s1", "--to-dir=/b"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseFlags(testSpecs, []string{"--to-dir=/b", "--session=s1", "--from-dir=/a", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("order changed result:\n%+v\n%+v", a, b)
	}
}

func TestParseValueFlagRequiresValue(t *testing.T) {
	for _, args := range [][]string{{"--grep"}, {"--grep", "--json"}, {"--grep="}} {
		_, err := parseFlags(testSpecs, args)
		if ue := mustUsage(t, err); !strings.Contains(ue.Msg, "--grep") {
			t.Fatalf("%v: %q", args, ue.Msg)
		}
	}
	p, err := parseFlags(testSpecs, []string{"--grep", "^fix"})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Value("grep"); v != "^fix" {
		t.Fatalf("grep = %q", v)
	}
}

func TestParseDoubleDashTerminatorIsUsageError(t *testing.T) {
	_, err := parseFlags(testSpecs, []string{"--json", "--", "x"})
	mustUsage(t, err)
	_, err = parseFlags(testSpecs, []string{"--"})
	mustUsage(t, err)
}

func TestCommonSpecs(t *testing.T) {
	p, err := parseFlags(commonSpecs(), []string{"--json", "--claude-dir", "/c", "--claude-json=/j"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Flag("json") {
		t.Fatal("json")
	}
	if v, _ := p.Value("claude-dir"); v != "/c" {
		t.Fatal(v)
	}
	_, err = parseFlags(commonSpecs(), []string{"--claude-dir"})
	mustUsage(t, err)
}
