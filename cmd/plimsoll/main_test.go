package main

import (
	"bytes"
	"testing"
)

func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 || out.String() != "plimsoll dev (none, unknown)\n" {
		t.Fatalf("exit %d: %q", code, out.String())
	}
}
