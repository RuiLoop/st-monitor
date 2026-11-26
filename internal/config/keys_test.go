package config

import (
	"testing"
)

func TestMouflonKeys(t *testing.T) {
	keys := MouflonKeys()
	if len(keys) != 11 {
		t.Fatalf("got %d keys, want 11", len(keys))
	}
	if got := keys["NTK9aqcLmNFMWrpQ"]; got != "tOcYOap4Ty1l9Jzb" {
		t.Fatalf("unexpected key mapping: %q", got)
	}
}
