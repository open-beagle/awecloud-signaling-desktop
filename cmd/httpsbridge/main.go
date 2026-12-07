//go:build darwin

package main

/*
#include <launch.h>
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/httpsbridge"
)

func main() {
	listener, err := activatedListener()
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := httpsbridge.Serve(ctx, listener, httpsbridge.TargetAddr); err != nil {
		log.Fatal(err)
	}
}

// launchd binds privileged 127.0.0.1:443 before starting this process as
// the unprivileged nobody account. The helper itself never runs as root.
func activatedListener() (net.Listener, error) {
	name := C.CString("https")
	defer C.free(unsafe.Pointer(name))
	var fds *C.int
	var count C.size_t
	if code := C.launch_activate_socket(name, &fds, &count); code != 0 {
		return nil, fmt.Errorf("launchd socket activation: %w", syscall.Errno(code))
	}
	defer C.free(unsafe.Pointer(fds))
	if count != 1 {
		return nil, fmt.Errorf("expected one launchd HTTPS socket, got %d", count)
	}
	fd := unsafe.Slice(fds, int(count))[0]
	file := os.NewFile(uintptr(fd), "launchd-https")
	if file == nil {
		return nil, fmt.Errorf("invalid launchd HTTPS socket")
	}
	defer file.Close()
	return net.FileListener(file)
}
