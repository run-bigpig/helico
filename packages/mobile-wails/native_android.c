//go:build android && cgo

#include <jni.h>
#include <pthread.h>
#include <stdbool.h>
#include <stdlib.h>
#include <string.h>

extern void helicoAndroidResult(char *, char *);
extern void helicoAndroidEvent(char *, char *);

static JavaVM *java_vm;
static jobject android_host;
static pthread_mutex_t host_lock = PTHREAD_MUTEX_INITIALIZER;

JNIEXPORT void JNICALL Java_com_wails_app_HelicoNative_attach(JNIEnv *env, jobject host) {
    pthread_mutex_lock(&host_lock);
    (*env)->GetJavaVM(env, &java_vm);
    if (android_host != NULL) (*env)->DeleteGlobalRef(env, android_host);
    android_host = (*env)->NewGlobalRef(env, host);
    pthread_mutex_unlock(&host_lock);
}

JNIEXPORT void JNICALL Java_com_wails_app_HelicoNative_detach(JNIEnv *env, jobject host) {
    pthread_mutex_lock(&host_lock);
    if (android_host != NULL && (*env)->IsSameObject(env, host, android_host)) {
        (*env)->DeleteGlobalRef(env, android_host);
        android_host = NULL;
    }
    pthread_mutex_unlock(&host_lock);
}

static char *read_bytes(JNIEnv *env, jbyteArray input) {
    jsize len = (*env)->GetArrayLength(env, input);
    char *text = calloc((size_t)len + 1, 1);
    if (text != NULL) (*env)->GetByteArrayRegion(env, input, 0, len, (jbyte *)text);
    return text;
}

JNIEXPORT void JNICALL Java_com_wails_app_HelicoNative_result(JNIEnv *env, jclass type, jbyteArray id, jbyteArray payload) {
    char *request_id = read_bytes(env, id);
    char *response = read_bytes(env, payload);
    if (request_id && response) helicoAndroidResult(request_id, response);
    free(request_id);
    free(response);
}

JNIEXPORT void JNICALL Java_com_wails_app_HelicoNative_event(JNIEnv *env, jclass type, jbyteArray name, jbyteArray data) {
    char *event_name = read_bytes(env, name);
    char *event_data = read_bytes(env, data);
    if (event_name && event_data) helicoAndroidEvent(event_name, event_data);
    free(event_name);
    free(event_data);
}

bool helico_android_call(const char *id, const char *command, const char *payload) {
    pthread_mutex_lock(&host_lock);
    JavaVM *vm = java_vm;
    pthread_mutex_unlock(&host_lock);
    if (!vm) return false;
    JNIEnv *env;
    jint status = (*vm)->GetEnv(vm, (void **)&env, JNI_VERSION_1_6);
    bool attached = status == JNI_EDETACHED;
    if (attached) {
        if ((*vm)->AttachCurrentThread(vm, &env, NULL) != JNI_OK) return false;
    } else if (status != JNI_OK) {
        return false;
    }
    pthread_mutex_lock(&host_lock);
    jobject host = android_host == NULL ? NULL : (*env)->NewLocalRef(env, android_host);
    pthread_mutex_unlock(&host_lock);
    bool succeeded = false;
    if (host != NULL && (*env)->PushLocalFrame(env, 8) == JNI_OK) {
        jclass klass = (*env)->GetObjectClass(env, host);
        jmethodID dispatch = (*env)->GetMethodID(env, klass, "dispatch", "(Ljava/lang/String;Ljava/lang/String;[B)V");
        if (dispatch != NULL) {
            jstring request_id = (*env)->NewStringUTF(env, id);
            jstring action = (*env)->NewStringUTF(env, command);
            jsize len = (jsize)strlen(payload);
            jbyteArray data = (*env)->NewByteArray(env, len);
            if (data != NULL && request_id != NULL && action != NULL) {
                (*env)->SetByteArrayRegion(env, data, 0, len, (const jbyte *)payload);
                (*env)->CallVoidMethod(env, host, dispatch, request_id, action, data);
                succeeded = !(*env)->ExceptionCheck(env);
            }
        }
        (*env)->PopLocalFrame(env, NULL);
    }
    if ((*env)->ExceptionCheck(env)) (*env)->ExceptionClear(env);
    if (host != NULL) (*env)->DeleteLocalRef(env, host);
    if (attached) (*vm)->DetachCurrentThread(vm);
    return succeeded;
}
