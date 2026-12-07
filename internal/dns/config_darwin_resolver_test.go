//go:build darwin

package dns

import "testing"

func TestMacOSResolverContentMatchesManagedFormat(t *testing.T) {
	want := "# Added by Signal Desktop\nnameserver 127.0.0.1\nport 15353\n"
	if got := macOSResolverContent(15353); got != want {
		t.Fatalf("unexpected managed resolver content: %q", got)
	}
}

func TestSafeManagedResolverNameRejectsShellAndPathSyntax(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"beagle", true},
		{"verdantflare", true},
		{"studio.dev.verdantflare.ai", true},
		{"_dns-check.verdantflare", true},
		{"../other", false},
		{"studio.dev;touch /tmp/other", false},
		{"studio.dev'", false},
		{"studio dev", false},
		{"studio\ndev", false},
		{"studio..dev", false},
		{"Studio.dev", false},
	} {
		if got := safeManagedResolverName(tc.name); got != tc.want {
			t.Errorf("safeManagedResolverName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestQuoteShellArgKeepsSingleQuoteInsideArgument(t *testing.T) {
	if got, want := quoteShellArg("/etc/resolver/a'b"), "'/etc/resolver/a'\\''b'"; got != want {
		t.Fatalf("quoteShellArg = %q, want %q", got, want)
	}
}
