//go:build cgo

package main

/*
#cgo darwin CFLAGS: -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa
#cgo linux pkg-config: gtk+-3.0
#cgo windows LDFLAGS: -luser32 -lgdi32
#cgo interface_probe CFLAGS: -DJD2J_PROBE
#include "widgets.h"
*/
import "C"
import "unsafe"

func create(id, kind int, text string, x, y, w, h int) {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	if C.nw_add(C.int(id), C.int(kind), s, C.int(x), C.int(y), C.int(w), C.int(h)) == 0 {
		panic("native widget unavailable")
	}
}

// The accessible name of an entry is its placeholder unless it is renamed. The placeholder then becomes the description.
func rename(id int, name string) {
	s := C.CString(name)
	defer C.free(unsafe.Pointer(s))
	C.nw_rename(C.int(id), s)
}
func set(id int, value string) {
	s := C.CString(value)
	defer C.free(unsafe.Pointer(s))
	C.nw_set(C.int(id), s)
}
func get(id int) string {
	s := C.nw_get(C.int(id))
	defer C.free(unsafe.Pointer(s))
	return C.GoString(s)
}
func enable(id int, value bool) {
	var flag C.int
	if value {
		flag = 1
	}
	C.nw_enable(C.int(id), flag)
}
func fill(id int, values []string, at int) {
	C.nw_clear(C.int(id))
	for _, v := range values {
		s := C.CString(v)
		C.nw_append(C.int(id), s)
		C.free(unsafe.Pointer(s))
	}
	C.nw_select(C.int(id), C.int(at))
}
func updateRow(i int, text string) {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	C.nw_update(C.int(queue), C.int(i), s)
}
func scroll(end int) int   { return int(C.nw_scroll(C.int(queue), C.int(end))) }
func selection(id int) int { return int(C.nw_selection(C.int(id))) }
func choose(id, at int)    { C.nw_select(C.int(id), C.int(at)) }
func poll() int            { return int(C.nw_poll()) }
func wait(ms int)          { C.nw_wait(C.int(ms)) }
func openWindow() bool     { return C.nw_open(940, 636) != 0 }
func present() bool        { return C.nw_show() != 0 }
func press(id int) int     { return int(C.nw_press(C.int(id))) }
