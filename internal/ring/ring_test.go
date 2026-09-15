package ring

import (
	"reflect"
	"testing"
)

func TestKeepsLastN(t *testing.T) {
	b := New(3)
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		b.Push(s)
	}
	if got := b.Lines(); !reflect.DeepEqual(got, []string{"c", "d", "e"}) {
		t.Fatalf("got %v", got)
	}
	if b.Len() != 3 {
		t.Fatalf("len %d", b.Len())
	}
}

func TestPartialFill(t *testing.T) {
	b := New(4)
	b.Push("x")
	b.Push("y")
	if got := b.Lines(); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAnsiResetAppended(t *testing.T) {
	b := New(2)
	b.Push("\x1b[31mred")
	b.Push("plain")
	got := b.Lines()
	if got[0] != "\x1b[31mred\x1b[0m" {
		t.Fatalf("no reset appended: %q", got[0])
	}
	if got[1] != "plain" {
		t.Fatalf("plain line altered: %q", got[1])
	}
}

func TestNoDoubleReset(t *testing.T) {
	b := New(1)
	b.Push("\x1b[31mred\x1b[0m")
	if got := b.Lines()[0]; got != "\x1b[31mred\x1b[0m" {
		t.Fatalf("double reset: %q", got)
	}
}
