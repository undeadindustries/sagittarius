//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit -framework WebKit

#import <AppKit/AppKit.h>
#import <WebKit/WebKit.h>
#import <objc/runtime.h>

static BOOL sagittariusAcceptsFirstMouse(id self, SEL _cmd, NSEvent *event) {
	(void)self;
	(void)_cmd;
	(void)event;
	return YES;
}

// sagittariusEnableWebViewFirstMouse overrides acceptsFirstMouse: on WKWebView
// so clicking Stop (or any control) inside an unfocused Sagittarius window
// both activates the window and delivers the click to WebKit on the first press.
static void sagittariusEnableWebViewFirstMouse(void) {
	Class cls = [WKWebView class];
	if (cls == Nil) {
		return;
	}
	SEL sel = @selector(acceptsFirstMouse:);
	Method existing = class_getInstanceMethod(cls, sel);
	const char *types = existing != NULL ? method_getTypeEncoding(existing) : "B@:@";
	class_replaceMethod(cls, sel, (IMP)sagittariusAcceptsFirstMouse, types);
}

static int sagittariusHasWebViewFirstMouse(void) {
	Class cls = [WKWebView class];
	if (cls == Nil) {
		return 0;
	}
	Method m = class_getInstanceMethod(cls, @selector(acceptsFirstMouse:));
	if (m == NULL) {
		return 0;
	}
	return method_getImplementation(m) == (IMP)sagittariusAcceptsFirstMouse ? 1 : 0;
}
*/
import "C"

func enableWebViewFirstMouse() {
	C.sagittariusEnableWebViewFirstMouse()
}

func hasWebViewFirstMouse() bool {
	return C.sagittariusHasWebViewFirstMouse() != 0
}
