//go:build !windows

package host

import "net/http"

func registerNativeDesktop(mux *http.ServeMux, shutdown <-chan struct{}) func() {
	registerDesktopClipboard(mux, false, nil, nil)
	return registerDesktop(mux, desktopBackend{}, shutdown)
}
