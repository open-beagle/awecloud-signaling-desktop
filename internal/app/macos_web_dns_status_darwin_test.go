//go:build darwin

package app

import "testing"

func TestScutilHasExactWebResolverRequiresOneMatchingBlock(t *testing.T) {
	valid := []byte(`DNS configuration
resolver #8
  domain   : studio.dev.example.com
  nameserver[0] : 127.0.0.1
  port     : 15353
resolver #9
  domain   : beagle
  nameserver[0] : 127.0.0.1
  port     : 15353
`)
	if !scutilHasExactWebResolver(valid, "studio.dev.example.com", 15353) {
		t.Fatal("rejected exact Web resolver")
	}
	for _, tc := range []struct {
		name   string
		output string
	}{
		{"wrong port", "resolver #8\n domain : studio.dev.example.com\n nameserver[0] : 127.0.0.1\n port : 53\n"},
		{"wrong server", "resolver #8\n domain : studio.dev.example.com\n nameserver[0] : 1.1.1.1\n port : 15353\n"},
		{"different blocks", "resolver #8\n domain : studio.dev.example.com\n port : 15353\nresolver #9\n nameserver[0] : 127.0.0.1\n"},
		{"domain prefix", "resolver #8\n domain : studio.dev.example.com.evil\n nameserver[0] : 127.0.0.1\n port : 15353\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if scutilHasExactWebResolver([]byte(tc.output), "studio.dev.example.com", 15353) {
				t.Fatal("accepted mismatched Web resolver")
			}
		})
	}
}
