//go:build cgo && android

package main

/*
#include <stdint.h>
extern void vk_android_dispatch_event(int64_t session_handle, int32_t kind, const char* provider_id, const char* text, const char* payload_json);
*/
import "C"

func dispatchAndroidEvent(sessionHandle int64, kind int32, prov, text, payload *C.char) {
	C.vk_android_dispatch_event(C.int64_t(sessionHandle), C.int32_t(kind), prov, text, payload)
}
