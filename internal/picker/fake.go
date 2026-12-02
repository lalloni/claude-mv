package picker

// FakeCall records the arguments of one Fake.Pick call.
type FakeCall struct {
	Items []Item
	Opts  Options
}

// Fake is a Picker for tests: it records every call and returns Select, or
// nil and Err when Err is set.
type Fake struct {
	Select []int
	Err    error
	Calls  []FakeCall
}

// Pick implements Picker.
func (f *Fake) Pick(items []Item, opts Options) ([]int, error) {
	if len(items) == 0 {
		return nil, ErrNoItems
	}
	f.Calls = append(f.Calls, FakeCall{Items: items, Opts: opts})
	if f.Err != nil {
		return nil, f.Err
	}
	return f.Select, nil
}
