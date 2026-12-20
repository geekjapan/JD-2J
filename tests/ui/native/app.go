//go:build interface_probe && cgo

package main

/*
#cgo darwin CFLAGS: -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa
#cgo linux pkg-config: gtk+-3.0
#cgo windows LDFLAGS: -luser32
#include <stdlib.h>

#if defined(__APPLE__)
#import <Cocoa/Cocoa.h>

static NSWindow *panel;
static NSButton *button;
static BOOL pressed;
@interface PairTarget : NSObject
-(void)activate:(id)sender;
@end
@implementation PairTarget
-(void)activate:(id)sender { pressed = YES; }
@end
static PairTarget *target;

static int displayPanel(const char *origin) {
	@autoreleasepool {
		[NSApplication sharedApplication];
		[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
		[NSApp finishLaunching];
		panel = [[NSWindow alloc] initWithContentRect:NSMakeRect(0,0,800,560)
			styleMask:NSWindowStyleMaskTitled|NSWindowStyleMaskClosable backing:NSBackingStoreBuffered defer:NO];
		panel.releasedWhenClosed = NO;
		panel.title = @"JD-2J";
		NSTextField *heading = [NSTextField labelWithString:@"ダウンロードを管理"];
		heading.font = [NSFont boldSystemFontOfSize:24];
		[heading sizeToFit];
		[heading setFrameOrigin:NSMakePoint(225,335)];
		NSTextField *address = [NSTextField labelWithString:[NSString stringWithUTF8String:origin]];
		[address setFrameOrigin:NSMakePoint(225,298)];
		target = [PairTarget new];
		button = [NSButton buttonWithTitle:@"接続をリクエスト" target:target action:@selector(activate:)];
		button.frame = NSMakeRect(218,226,364,45);
		[panel.contentView addSubview:heading];
		[panel.contentView addSubview:address];
		[panel.contentView addSubview:button];
		[panel center];
		[panel orderFrontRegardless];
		[panel displayIfNeeded];
		[NSApp updateWindows];
		return panel.isVisible && button.window == panel;
	}
}
static int waitAction(int autoClick) {
	pressed = NO;
	if (autoClick) [button performClick:nil];
	while (panel.isVisible && !pressed) {
		@autoreleasepool {
			NSEvent *event = [NSApp nextEventMatchingMask:NSEventMaskAny untilDate:[NSDate distantFuture]
				inMode:NSDefaultRunLoopMode dequeue:YES];
			if (event) [NSApp sendEvent:event];
			[NSApp updateWindows];
		}
	}
	return pressed;
}
static int setCaption(const char *s) {
	@autoreleasepool {
		button.title = [NSString stringWithUTF8String:s];
		[button displayIfNeeded];
		return panel.isVisible && [button.title isEqualToString:[NSString stringWithUTF8String:s]];
	}
}

#elif defined(__linux__)
#include <gtk/gtk.h>
static GtkWidget *panel, *button;
static int pressed, closed;

static void closePanel(GtkWidget *w, gpointer data) { closed = 1; }
static void activate(GtkWidget *w, gpointer data) { pressed = 1; }
static int displayPanel(const char *origin) {
	if (!gtk_init_check(NULL, NULL)) return 0;
	panel = gtk_window_new(GTK_WINDOW_TOPLEVEL);
	gtk_window_set_title(GTK_WINDOW(panel), "JD-2J");
	gtk_window_set_default_size(GTK_WINDOW(panel), 800, 560);
	GtkWidget *stack = gtk_box_new(GTK_ORIENTATION_VERTICAL, 20);
	gtk_widget_set_halign(stack, GTK_ALIGN_CENTER);
	gtk_widget_set_valign(stack, GTK_ALIGN_CENTER);
	gtk_container_add(GTK_CONTAINER(panel), stack);
	gtk_container_add(GTK_CONTAINER(stack), gtk_label_new("ダウンロードを管理"));
	gtk_container_add(GTK_CONTAINER(stack), gtk_label_new(origin));
	button = gtk_button_new_with_label("接続をリクエスト");
	gtk_container_add(GTK_CONTAINER(stack), button);
	g_signal_connect(panel, "destroy", G_CALLBACK(closePanel), NULL);
	g_signal_connect(button, "clicked", G_CALLBACK(activate), NULL);
	gtk_widget_show_all(panel);
	while (gtk_events_pending()) gtk_main_iteration_do(FALSE);
	return gtk_widget_get_mapped(panel) && gtk_widget_get_mapped(button);
}
static int waitAction(int autoClick) {
	pressed = 0;
	if (autoClick) gtk_button_clicked(GTK_BUTTON(button));
	while (!closed && !pressed) gtk_main_iteration_do(TRUE);
	return pressed;
}
static int setCaption(const char *s) {
	gtk_button_set_label(GTK_BUTTON(button), s);
	return !g_strcmp0(gtk_button_get_label(GTK_BUTTON(button)), s);
}

#elif defined(_WIN32)
#include <windows.h>
static HWND panel, button;
static int pressed;
static LRESULT CALLBACK dispatch(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
	if (msg == WM_COMMAND && (HWND)lp == button && HIWORD(wp) == BN_CLICKED) {
		pressed = 1;
		return 0;
	}
	if (msg == WM_DESTROY) {
		PostQuitMessage(0);
		return 0;
	}
	return DefWindowProcW(hwnd, msg, wp, lp);
}
static int displayPanel(const char *origin) {
	HINSTANCE instance = GetModuleHandleW(NULL);
	WNDCLASSW wc = {0};
	wc.lpfnWndProc = dispatch;
	wc.hInstance = instance;
	wc.hbrBackground = (HBRUSH)(COLOR_WINDOW+1);
	wc.hCursor = LoadCursorW(NULL, MAKEINTRESOURCEW(32512));
	wc.lpszClassName = L"JD2JPairWindow";
	if (!RegisterClassW(&wc)) return 0;
	panel = CreateWindowExW(0, wc.lpszClassName, L"JD-2J", WS_OVERLAPPEDWINDOW,
		CW_USEDEFAULT, CW_USEDEFAULT, 800, 560, NULL, NULL, instance, NULL);
	DWORD child = WS_CHILD|WS_VISIBLE;
	if (!panel || !CreateWindowExW(0, L"STATIC", L"ダウンロードを管理", child, 220, 155, 360, 36, panel, NULL, instance, NULL)
		|| !CreateWindowExA(0, "STATIC", origin, child, 220, 202, 360, 36, panel, NULL, instance, NULL)) return 0;
	button = CreateWindowExW(0, L"BUTTON", L"接続をリクエスト", child|WS_TABSTOP, 220, 250, 360, 48, panel, NULL, instance, NULL);
	ShowWindow(panel, SW_SHOWNORMAL);
	UpdateWindow(panel);
	return IsWindowVisible(panel) && IsWindowVisible(button);
}
static int waitAction(int autoClick) {
	pressed = 0;
	if (autoClick) SendMessageW(button, BM_CLICK, 0, 0);
	MSG event;
	while (!pressed && GetMessageW(&event, NULL, 0, 0)>0) {
		TranslateMessage(&event);
		DispatchMessageW(&event);
	}
	return pressed;
}
static int setCaption(const char *s) {
	WCHAR text[128];
	return MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s, -1, text, 128) && SetWindowTextW(button, text);
}
#endif
*/
import "C"
import "unsafe"

func openWindow(origin string) bool {
	s := C.CString(origin)
	defer C.free(unsafe.Pointer(s))
	return C.displayPanel(s) != 0
}
func clicked(auto bool) bool {
	if auto {
		return C.waitAction(1) != 0
	}
	return C.waitAction(0) != 0
}
func caption(value string) bool {
	s := C.CString(value)
	defer C.free(unsafe.Pointer(s))
	return C.setCaption(s) != 0
}
