package xdcc

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestStripFormatting(t *testing.T) {
	cases := map[string]string{
		"plain":                          "plain",
		"\x0304Nuovo client\x03 ok":      "Nuovo client ok",
		"\x0300,04 ATTENZIONE \x0300,12": " ATTENZIONE ",
		"\x02bold\x02 \x1funder\x0f":     "bold under",
		"\x0312,":                        ",",
		"price \x033,5€":                 "price €",
		"\x04ff0000red":                  "red",
	}
	for in, want := range cases {
		if got := StripFormatting(in); got != want {
			t.Errorf("StripFormatting(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSASLPlainChunks(t *testing.T) {
	c := saslPlainChunks("nick", "pw")
	if len(c) != 1 {
		t.Fatalf("chunks = %v", c)
	}
	raw, _ := base64.StdEncoding.DecodeString(c[0])
	if string(raw) != "nick\x00nick\x00pw" {
		t.Errorf("payload = %q", raw)
	}
	// 300 raw bytes encode to exactly 400 base64 chars: a "+" must follow.
	long := saslPlainChunks("n", strings.Repeat("x", 300-4))
	if len(long) != 2 || len(long[0]) != 400 || long[1] != "+" {
		t.Errorf("long chunks: %d %q", len(long), long[len(long)-1])
	}
}
