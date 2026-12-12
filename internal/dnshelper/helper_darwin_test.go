//go:build darwin

package dnshelper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolverSyncAndClearAreIdempotent(t *testing.T) {
	dir := t.TempDir()
	owner := uint32(os.Getuid())
	req := Request{Action: "sync", Names: []string{"beagle", "verdantflare", "studio.dev.verdantflare.ai"}}
	for i := 0; i < 2; i++ {
		if err := applyRequest(dir, owner, req); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range req.Names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != content {
			t.Fatalf("resolver %s not installed: %v", name, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := applyRequest(dir, owner, Request{Action: "clear"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range req.Names {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("resolver %s remained after clear: %v", name, err)
		}
	}
}

func TestResolverHelperRejectsForeignFilesAndNames(t *testing.T) {
	dir := t.TempDir()
	owner := uint32(os.Getuid())
	if err := validateRequest(Request{Action: "sync", Names: []string{"example.com"}}); err == nil {
		t.Fatal("foreign name accepted")
	}
	path := filepath.Join(dir, "beagle")
	if err := os.WriteFile(path, []byte("nameserver 8.8.8.8\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := applyRequest(dir, owner, Request{Action: "sync", Names: []string{"beagle"}}); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatalf("foreign resolver overwritten: %v", err)
	}
	if err := applyRequest(dir, owner, Request{Action: "clear"}); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatalf("foreign resolver deleted: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "other"), path); err != nil {
		t.Fatal(err)
	}
	if err := applyRequest(dir, owner, Request{Action: "sync", Names: []string{"beagle"}}); err == nil {
		t.Fatal("symlinked resolver accepted")
	}
}
