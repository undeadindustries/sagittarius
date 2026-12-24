//go:build darwin && cgo

package main

import "testing"

func TestEnableWebViewFirstMouseInstallsAcceptsFirstMouse(t *testing.T) {
	enableWebViewFirstMouse()
	if !hasWebViewFirstMouse() {
		t.Fatal("expected WKWebView to accept first mouse after enableWebViewFirstMouse")
	}
}
