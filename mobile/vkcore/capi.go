//go:build cgo

package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef void (*vk_event_cb)(int64_t session_handle, int32_t kind, const char* provider_id, const char* text, const char* payload_json, void* user_data);

static inline void vk_invoke_c_cb(vk_event_cb cb, int64_t session_handle, int32_t kind, const char* provider_id, const char* text, const char* payload_json, void* user_data) {
    if (cb != NULL) {
        cb(session_handle, kind, provider_id, text, payload_json, user_data);
    }
}

#ifdef __ANDROID__
extern void vk_android_dispatch_event(int64_t session_handle, int32_t kind, const char* provider_id, const char* text, const char* payload_json);
#endif
*/
import "C"
import (
	"sync"
	"unsafe"
)

var (
	cCallbackMu sync.RWMutex
	cCallbacks  = map[int64]cCallbackEntry{}
)

type cCallbackEntry struct {
	cb       C.vk_event_cb
	userData unsafe.Pointer
	android  bool
}

func dispatchNativeEvent(sessionHandle int64, kind int32, providerID, text, payloadJSON string) {
	cCallbackMu.RLock()
	entry, ok := cCallbacks[sessionHandle]
	cCallbackMu.RUnlock()
	if !ok {
		return
	}
	cProv := C.CString(providerID)
	cText := C.CString(text)
	cPayload := C.CString(payloadJSON)
	defer C.free(unsafe.Pointer(cProv))
	defer C.free(unsafe.Pointer(cText))
	defer C.free(unsafe.Pointer(cPayload))

	if entry.android {
		dispatchAndroidEvent(sessionHandle, kind, cProv, cText, cPayload)
		return
	}
	C.vk_invoke_c_cb(entry.cb, C.int64_t(sessionHandle), C.int32_t(kind), cProv, cText, cPayload, entry.userData)
}

//export vk_free_string
func vk_free_string(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

//export vk_engine_new
func vk_engine_new(dataDir *C.char, profilesJSON *C.char, errOut **C.char) C.int64_t {
	dir := ""
	if dataDir != nil {
		dir = C.GoString(dataDir)
	}
	raw := ""
	if profilesJSON != nil {
		raw = C.GoString(profilesJSON)
	}
	h, err := defaultRuntime.CreateEngine(dir, raw)
	if err != nil {
		if errOut != nil {
			*errOut = C.CString(err.Error())
		}
		return 0
	}
	return C.int64_t(h)
}

//export vk_engine_close
func vk_engine_close(engineHandle C.int64_t) {
	_ = defaultRuntime.CloseEngine(int64(engineHandle))
}

//export vk_engine_apply_profiles
func vk_engine_apply_profiles(engineHandle C.int64_t, profilesJSON *C.char) *C.char {
	if profilesJSON == nil {
		return C.CString("profilesJSON is null")
	}
	if err := defaultRuntime.ApplyProfilesJSON(int64(engineHandle), C.GoString(profilesJSON)); err != nil {
		return C.CString(err.Error())
	}
	return nil
}

//export vk_engine_list_profiles
func vk_engine_list_profiles(engineHandle C.int64_t) *C.char {
	out, err := defaultRuntime.ListProfilesJSON(int64(engineHandle))
	if err != nil {
		return C.CString("[]")
	}
	return C.CString(out)
}

//export vk_engine_get_bundle
func vk_engine_get_bundle(engineHandle C.int64_t) *C.char {
	out, err := defaultRuntime.GetBundleJSON(int64(engineHandle))
	if err != nil {
		return C.CString("{}")
	}
	return C.CString(out)
}

//export vk_engine_set_active_profile
func vk_engine_set_active_profile(engineHandle C.int64_t, profileID *C.char) *C.char {
	pid := ""
	if profileID != nil {
		pid = C.GoString(profileID)
	}
	if err := defaultRuntime.SetActiveProfile(int64(engineHandle), pid); err != nil {
		return C.CString(err.Error())
	}
	return nil
}

//export vk_engine_prewarm
func vk_engine_prewarm(engineHandle C.int64_t, profileID *C.char) *C.char {
	pid := ""
	if profileID != nil {
		pid = C.GoString(profileID)
	}
	if err := defaultRuntime.Prewarm(int64(engineHandle), pid); err != nil {
		return C.CString(err.Error())
	}
	return nil
}

//export vk_session_start
func vk_session_start(engineHandle C.int64_t, profileID *C.char, sessionID *C.char, cb C.vk_event_cb, userData unsafe.Pointer, errOut **C.char) C.int64_t {
	pid, sid := "", ""
	if profileID != nil {
		pid = C.GoString(profileID)
	}
	if sessionID != nil {
		sid = C.GoString(sessionID)
	}
	var assignedHandle int64
	var mu sync.Mutex
	sh, err := defaultRuntime.StartSession(int64(engineHandle), pid, sid, func(h int64, kind int32, prov, text, payload string) {
		mu.Lock()
		if assignedHandle == 0 {
			assignedHandle = h
			cCallbackMu.Lock()
			cCallbacks[h] = cCallbackEntry{cb: cb, userData: userData}
			cCallbackMu.Unlock()
		}
		mu.Unlock()
		dispatchNativeEvent(h, kind, prov, text, payload)
	})
	if err != nil {
		if errOut != nil {
			*errOut = C.CString(err.Error())
		}
		return 0
	}
	mu.Lock()
	if assignedHandle == 0 {
		assignedHandle = sh
		cCallbackMu.Lock()
		cCallbacks[sh] = cCallbackEntry{cb: cb, userData: userData}
		cCallbackMu.Unlock()
	}
	mu.Unlock()
	return C.int64_t(sh)
}

//export vk_session_start_android
func vk_session_start_android(engineHandle C.int64_t, profileID *C.char, sessionID *C.char, errOut **C.char) C.int64_t {
	pid, sid := "", ""
	if profileID != nil {
		pid = C.GoString(profileID)
	}
	if sessionID != nil {
		sid = C.GoString(sessionID)
	}
	var assignedHandle int64
	var mu sync.Mutex
	sh, err := defaultRuntime.StartSession(int64(engineHandle), pid, sid, func(h int64, kind int32, prov, text, payload string) {
		mu.Lock()
		if assignedHandle == 0 {
			assignedHandle = h
			cCallbackMu.Lock()
			cCallbacks[h] = cCallbackEntry{android: true}
			cCallbackMu.Unlock()
		}
		mu.Unlock()
		dispatchNativeEvent(h, kind, prov, text, payload)
	})
	if err != nil {
		if errOut != nil {
			*errOut = C.CString(err.Error())
		}
		return 0
	}
	mu.Lock()
	if assignedHandle == 0 {
		assignedHandle = sh
		cCallbackMu.Lock()
		cCallbacks[sh] = cCallbackEntry{android: true}
		cCallbackMu.Unlock()
	}
	mu.Unlock()
	return C.int64_t(sh)
}

//export vk_session_push_pcm16
func vk_session_push_pcm16(sessionHandle C.int64_t, pcmBytes unsafe.Pointer, length C.int32_t) C.int32_t {
	if pcmBytes == nil || length <= 0 {
		return 0
	}
	slice := C.GoBytes(pcmBytes, C.int(length))
	if err := defaultRuntime.PushPCM16Bytes(int64(sessionHandle), slice); err != nil {
		return -1
	}
	return 0
}

//export vk_session_finish
func vk_session_finish(sessionHandle C.int64_t) C.int32_t {
	err := defaultRuntime.FinishSession(int64(sessionHandle))
	cCallbackMu.Lock()
	delete(cCallbacks, int64(sessionHandle))
	cCallbackMu.Unlock()
	if err != nil {
		return -1
	}
	return 0
}

//export vk_session_cancel
func vk_session_cancel(sessionHandle C.int64_t) C.int32_t {
	err := defaultRuntime.CancelSession(int64(sessionHandle))
	cCallbackMu.Lock()
	delete(cCallbacks, int64(sessionHandle))
	cCallbackMu.Unlock()
	if err != nil {
		return -1
	}
	return 0
}

//export vk_bridge_start
func vk_bridge_start(engineHandle C.int64_t, addr *C.char, token *C.char, errOut **C.char) *C.char {
	a, tok := "", ""
	if addr != nil {
		a = C.GoString(addr)
	}
	if token != nil {
		tok = C.GoString(token)
	}
	bound, err := defaultRuntime.StartLocalBridge(int64(engineHandle), a, tok)
	if err != nil {
		if errOut != nil {
			*errOut = C.CString(err.Error())
		}
		return nil
	}
	return C.CString(bound)
}

//export vk_bridge_stop
func vk_bridge_stop(engineHandle C.int64_t) C.int32_t {
	if err := defaultRuntime.StopLocalBridge(int64(engineHandle)); err != nil {
		return -1
	}
	return 0
}

//export vk_bridge_status
func vk_bridge_status(engineHandle C.int64_t) *C.char {
	return C.CString(defaultRuntime.LocalBridgeStatusJSON(int64(engineHandle)))
}
