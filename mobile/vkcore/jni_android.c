//go:build android && cgo

#include <jni.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "_cgo_export.h"

static JavaVM* g_vm = NULL;
static jclass g_bridge_cls = NULL;
static jmethodID g_on_event_mid = NULL;

JNIEXPORT jint JNICALL JNI_OnLoad(JavaVM* vm, void* reserved) {
    (void)reserved;
    g_vm = vm;
    JNIEnv* env = NULL;
    if ((*vm)->GetEnv(vm, (void**)&env, JNI_VERSION_1_6) != JNI_OK) {
        return JNI_ERR;
    }
    jclass local = (*env)->FindClass(env, "com/voicekey/android/core/VkCoreBridge");
    if (local != NULL) {
        g_bridge_cls = (jclass)(*env)->NewGlobalRef(env, local);
        (*env)->DeleteLocalRef(env, local);
        if (g_bridge_cls != NULL) {
            g_on_event_mid = (*env)->GetStaticMethodID(
                env, g_bridge_cls, "onNativeEvent",
                "(JILjava/lang/String;Ljava/lang/String;Ljava/lang/String;)V"
            );
        }
    }
    return JNI_VERSION_1_6;
}

void vk_android_dispatch_event(int64_t session_handle, int32_t kind, const char* provider_id, const char* text, const char* payload_json) {
    if (g_vm == NULL || g_bridge_cls == NULL || g_on_event_mid == NULL) {
        return;
    }
    JNIEnv* env = NULL;
    int attached = 0;
    jint st = (*g_vm)->GetEnv(g_vm, (void**)&env, JNI_VERSION_1_6);
    if (st == JNI_EDETACHED) {
        if ((*g_vm)->AttachCurrentThread(g_vm, &env, NULL) != 0) {
            return;
        }
        attached = 1;
    } else if (st != JNI_OK) {
        return;
    }

    jstring jProv = (*env)->NewStringUTF(env, provider_id ? provider_id : "");
    jstring jText = (*env)->NewStringUTF(env, text ? text : "");
    jstring jPayload = (*env)->NewStringUTF(env, payload_json ? payload_json : "");

    (*env)->CallStaticVoidMethod(env, g_bridge_cls, g_on_event_mid, (jlong)session_handle, (jint)kind, jProv, jText, jPayload);
    if ((*env)->ExceptionCheck(env)) {
        (*env)->ExceptionClear(env);
    }

    (*env)->DeleteLocalRef(env, jProv);
    (*env)->DeleteLocalRef(env, jText);
    (*env)->DeleteLocalRef(env, jPayload);

    if (attached) {
        (*g_vm)->DetachCurrentThread(g_vm);
    }
}

JNIEXPORT jlong JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeCreateEngine(
    JNIEnv* env, jclass cls, jstring jDataDir, jstring jProfilesJson
) {
    (void)cls;
    const char* dataDir = jDataDir ? (*env)->GetStringUTFChars(env, jDataDir, NULL) : "";
    const char* profJson = jProfilesJson ? (*env)->GetStringUTFChars(env, jProfilesJson, NULL) : "";
    char* err = NULL;
    int64_t h = vk_engine_new((char*)dataDir, (char*)profJson, &err);
    if (jDataDir) (*env)->ReleaseStringUTFChars(env, jDataDir, dataDir);
    if (jProfilesJson) (*env)->ReleaseStringUTFChars(env, jProfilesJson, profJson);
    if (err != NULL) {
        vk_free_string(err);
    }
    return (jlong)h;
}

JNIEXPORT void JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeCloseEngine(
    JNIEnv* env, jclass cls, jlong engineHandle
) {
    (void)env; (void)cls;
    vk_engine_close((int64_t)engineHandle);
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeApplyProfiles(
    JNIEnv* env, jclass cls, jlong engineHandle, jstring jProfilesJson
) {
    (void)cls;
    const char* profJson = jProfilesJson ? (*env)->GetStringUTFChars(env, jProfilesJson, NULL) : "";
    char* err = vk_engine_apply_profiles((int64_t)engineHandle, (char*)profJson);
    if (jProfilesJson) (*env)->ReleaseStringUTFChars(env, jProfilesJson, profJson);
    if (err == NULL) {
        return NULL;
    }
    jstring jErr = (*env)->NewStringUTF(env, err);
    vk_free_string(err);
    return jErr;
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeListProfiles(
    JNIEnv* env, jclass cls, jlong engineHandle
) {
    (void)cls;
    char* out = vk_engine_list_profiles((int64_t)engineHandle);
    jstring jOut = (*env)->NewStringUTF(env, out ? out : "[]");
    if (out) vk_free_string(out);
    return jOut;
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeGetBundle(
    JNIEnv* env, jclass cls, jlong engineHandle
) {
    (void)cls;
    char* out = vk_engine_get_bundle((int64_t)engineHandle);
    jstring jOut = (*env)->NewStringUTF(env, out ? out : "{}");
    if (out) vk_free_string(out);
    return jOut;
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeSetActiveProfile(
    JNIEnv* env, jclass cls, jlong engineHandle, jstring jProfileId
) {
    (void)cls;
    const char* pid = jProfileId ? (*env)->GetStringUTFChars(env, jProfileId, NULL) : "";
    char* err = vk_engine_set_active_profile((int64_t)engineHandle, (char*)pid);
    if (jProfileId) (*env)->ReleaseStringUTFChars(env, jProfileId, pid);
    if (err == NULL) return NULL;
    jstring jErr = (*env)->NewStringUTF(env, err);
    vk_free_string(err);
    return jErr;
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativePrewarm(
    JNIEnv* env, jclass cls, jlong engineHandle, jstring jProfileId
) {
    (void)cls;
    const char* pid = jProfileId ? (*env)->GetStringUTFChars(env, jProfileId, NULL) : "";
    char* err = vk_engine_prewarm((int64_t)engineHandle, (char*)pid);
    if (jProfileId) (*env)->ReleaseStringUTFChars(env, jProfileId, pid);
    if (err == NULL) return NULL;
    jstring jErr = (*env)->NewStringUTF(env, err);
    vk_free_string(err);
    return jErr;
}

JNIEXPORT jlong JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeStartSession(
    JNIEnv* env, jclass cls, jlong engineHandle, jstring jProfileId, jstring jSessionId
) {
    (void)cls;
    const char* pid = jProfileId ? (*env)->GetStringUTFChars(env, jProfileId, NULL) : "";
    const char* sid = jSessionId ? (*env)->GetStringUTFChars(env, jSessionId, NULL) : "";
    char* err = NULL;
    int64_t sh = vk_session_start_android((int64_t)engineHandle, (char*)pid, (char*)sid, &err);
    if (jProfileId) (*env)->ReleaseStringUTFChars(env, jProfileId, pid);
    if (jSessionId) (*env)->ReleaseStringUTFChars(env, jSessionId, sid);
    if (err != NULL) vk_free_string(err);
    return (jlong)sh;
}

JNIEXPORT jint JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativePushPcm16(
    JNIEnv* env, jclass cls, jlong sessionHandle, jbyteArray jPcm, jint offset, jint length
) {
    (void)cls;
    if (jPcm == NULL || length <= 0) return 0;
    jsize arrLen = (*env)->GetArrayLength(env, jPcm);
    if (offset < 0 || offset + length > arrLen) return -2;
    jbyte* ptr = (*env)->GetByteArrayElements(env, jPcm, NULL);
    if (ptr == NULL) return -3;
    int32_t rc = vk_session_push_pcm16((int64_t)sessionHandle, (void*)(ptr + offset), (int32_t)length);
    (*env)->ReleaseByteArrayElements(env, jPcm, ptr, JNI_ABORT);
    return (jint)rc;
}

JNIEXPORT jint JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeFinishSession(
    JNIEnv* env, jclass cls, jlong sessionHandle
) {
    (void)env; (void)cls;
    return (jint)vk_session_finish((int64_t)sessionHandle);
}

JNIEXPORT jint JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeCancelSession(
    JNIEnv* env, jclass cls, jlong sessionHandle
) {
    (void)env; (void)cls;
    return (jint)vk_session_cancel((int64_t)sessionHandle);
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeStartLocalBridge(
    JNIEnv* env, jclass cls, jlong engineHandle, jstring jAddr, jstring jToken
) {
    (void)cls;
    const char* addr = jAddr ? (*env)->GetStringUTFChars(env, jAddr, NULL) : "";
    const char* token = jToken ? (*env)->GetStringUTFChars(env, jToken, NULL) : "";
    char* err = NULL;
    char* bound = vk_bridge_start((int64_t)engineHandle, (char*)addr, (char*)token, &err);
    if (jAddr) (*env)->ReleaseStringUTFChars(env, jAddr, addr);
    if (jToken) (*env)->ReleaseStringUTFChars(env, jToken, token);
    if (err != NULL) {
        vk_free_string(err);
    }
    if (bound == NULL) {
        return (*env)->NewStringUTF(env, "");
    }
    jstring jBound = (*env)->NewStringUTF(env, bound);
    vk_free_string(bound);
    return jBound;
}

JNIEXPORT jint JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeStopLocalBridge(
    JNIEnv* env, jclass cls, jlong engineHandle
) {
    (void)env; (void)cls;
    return (jint)vk_bridge_stop((int64_t)engineHandle);
}

JNIEXPORT jstring JNICALL Java_com_voicekey_android_core_VkCoreBridge_nativeLocalBridgeStatus(
    JNIEnv* env, jclass cls, jlong engineHandle
) {
    (void)cls;
    char* out = vk_bridge_status((int64_t)engineHandle);
    jstring jOut = (*env)->NewStringUTF(env, out ? out : "{\"running\":false}");
    if (out) vk_free_string(out);
    return jOut;
}
