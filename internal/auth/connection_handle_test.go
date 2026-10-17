package auth

import (
	"fmt"
	"strings"
	"testing"
)

func TestConnectionHandleRoundTripsAndFormatsRedacted(t *testing.T) {
	handle, err := NewConnectionHandle()
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := ParseConnectionHandle(string(handle)); err != nil || parsed != handle {
		t.Fatalf("ParseConnectionHandle(minted) = %v, %v", parsed, err)
	}
	for _, formatted := range []string{fmt.Sprint(handle), fmt.Sprintf("%v %#v", handle, handle)} {
		if strings.Contains(formatted, string(handle)) {
			t.Fatalf("formatting exposed the handle: %s", formatted)
		}
	}
	for _, bad := range []string{"", string(handle)[:42], string(handle) + "A", "\n" + string(handle)[1:], strings.Repeat("+", 43)} {
		if _, err := ParseConnectionHandle(bad); err == nil {
			t.Errorf("ParseConnectionHandle(%q) accepted a spelling no handle has", bad)
		}
	}
}
