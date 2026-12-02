package picker

import (
	"errors"
	"reflect"
	"testing"
)

func TestFakeReturnsConfiguredSelectionAndRecordsCalls(t *testing.T) {
	f := &Fake{Select: []int{2, 0}}
	items := []Item{{Value: "a"}, {Value: "b"}, {Value: "c"}}
	opts := Options{Prompt: "p> ", Header: "h", Multi: true}

	got, err := f.Pick(items, opts)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if !reflect.DeepEqual(got, []int{2, 0}) {
		t.Fatalf("selection = %v, want [2 0]", got)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.Calls))
	}
	if !reflect.DeepEqual(f.Calls[0], FakeCall{Items: items, Opts: opts}) {
		t.Fatalf("recorded call = %+v", f.Calls[0])
	}
}

func TestFakeReturnsErrAbortedWhenConfigured(t *testing.T) {
	f := &Fake{Select: []int{1}, Err: ErrAborted}
	got, err := f.Pick([]Item{{Value: "a"}}, Options{})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if got != nil {
		t.Fatalf("selection = %v, want nil", got)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.Calls))
	}
}
