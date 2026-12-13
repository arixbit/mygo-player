#include <jni.h>
#include <stdint.h>

JNIEXPORT jlong JNICALL
Java_com_github_arixbit_mygo_1player_internal_mobilempv_MpvBridge_nativeNewSurfaceGlobalRef(
    JNIEnv *env, jclass clazz, jobject surface) {
    (void)clazz;
    if (surface == NULL) {
        return 0;
    }
    jobject globalRef = (*env)->NewGlobalRef(env, surface);
    return (jlong)(uintptr_t)globalRef;
}

JNIEXPORT void JNICALL
Java_com_github_arixbit_mygo_1player_internal_mobilempv_MpvBridge_nativeDeleteSurfaceGlobalRef(
    JNIEnv *env, jclass clazz, jlong ref) {
    (void)clazz;
    if (ref == 0) {
        return;
    }
    (*env)->DeleteGlobalRef(env, (jobject)(uintptr_t)ref);
}
