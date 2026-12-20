//go:build interface_probe && cgo

package driver

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

static void inspectPage(NSView *view) {
	if ([view isKindOfClass:WKWebView.class]) {
		[(WKWebView *)view evaluateJavaScript:@"document.visibilityState" completionHandler:nil];
		return;
	}
	for (NSView *child in view.subviews) inspectPage(child);
}

static void observeDesktop(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		[NSTimer scheduledTimerWithTimeInterval:2 repeats:YES block:^(NSTimer *timer) {
			for (NSWindow *window in NSApp.windows) inspectPage(window.contentView);
		}];
	});
}
*/
import "C"
import "os"

func init() {
	// A hidden WKWebView can suspend the DOM driver mid-test. Exclude all memory samples.
	if os.Getenv("JD2J_TEST_MODE") == "desktop" {
		C.observeDesktop()
	}
}
