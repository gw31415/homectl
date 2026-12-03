package main

import (
	"reflect"
	"testing"
)

func TestShlexSplit(t *testing.T) {
	for in, want := range map[string][]string{
		`homectl ac on --temp 26`:         {"homectl", "ac", "on", "--temp", "26"},
		`hue on 'my lamp' --brightness=5`: {"hue", "on", "my lamp", "--brightness=5"},
		`light "a\"b" c\ d`:               {"light", `a"b`, "c d"},
		`ac status # comment`:             {"ac", "status"},
		``:                                nil,
	} {
		got, err := shlexSplit(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := shlexSplit(`ac 'x`); err == nil {
		t.Error("閉じていない引用符を通した")
	}
}
