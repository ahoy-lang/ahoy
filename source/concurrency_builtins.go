package main

// concurrencyStdlibC implements the language-level Mutex, Atomic and Channel
// handles. Handles are intptr_t values so the existing type checker can carry
// opaque `Mutex`/`Atomic`/`Channel` spells without new C ABI types. The
// implementation is POSIX pthreads on Unix and Win32 primitives on Windows.
const concurrencyStdlibC = `
#ifdef _WIN32
#include <windows.h>
typedef struct { CRITICAL_SECTION lock; } AhoyStdMutex;
typedef struct { CRITICAL_SECTION lock; long long value; } AhoyStdAtomic;
typedef struct {
    CRITICAL_SECTION lock;
    CONDITION_VARIABLE cv;
    long long* data;
    int cap, head, tail, count, closed;
    long long last;
    int has_last;
} AhoyStdChannel;
void ahoy_std_lock_init(CRITICAL_SECTION* l) { InitializeCriticalSection(l); }
void ahoy_std_lock_destroy(CRITICAL_SECTION* l) { DeleteCriticalSection(l); }
void ahoy_std_lock_acquire(CRITICAL_SECTION* l) { EnterCriticalSection(l); }
void ahoy_std_lock_release(CRITICAL_SECTION* l) { LeaveCriticalSection(l); }
void ahoy_std_cond_init(CONDITION_VARIABLE* c) { InitializeConditionVariable(c); }
void ahoy_std_cond_wait(CONDITION_VARIABLE* c, CRITICAL_SECTION* l) { SleepConditionVariableCS(c, l, INFINITE); }
void ahoy_std_cond_wake(CONDITION_VARIABLE* c) { WakeConditionVariable(c); }
void ahoy_std_cond_wake_all(CONDITION_VARIABLE* c) { WakeAllConditionVariable(c); }
void ahoy_std_cond_destroy(CONDITION_VARIABLE* c) { (void)c; }
#else
#include <pthread.h>
typedef struct { pthread_mutex_t lock; } AhoyStdMutex;
typedef struct { pthread_mutex_t lock; long long value; } AhoyStdAtomic;
typedef struct {
    pthread_mutex_t lock;
    pthread_cond_t cv;
    long long* data;
    int cap, head, tail, count, closed;
    long long last;
    int has_last;
} AhoyStdChannel;
void ahoy_std_lock_init(pthread_mutex_t* l) { pthread_mutex_init(l, NULL); }
void ahoy_std_lock_destroy(pthread_mutex_t* l) { pthread_mutex_destroy(l); }
void ahoy_std_lock_acquire(pthread_mutex_t* l) { pthread_mutex_lock(l); }
void ahoy_std_lock_release(pthread_mutex_t* l) { pthread_mutex_unlock(l); }
void ahoy_std_cond_init(pthread_cond_t* c) { pthread_cond_init(c, NULL); }
void ahoy_std_cond_wait(pthread_cond_t* c, pthread_mutex_t* l) { pthread_cond_wait(c, l); }
void ahoy_std_cond_wake(pthread_cond_t* c) { pthread_cond_signal(c); }
void ahoy_std_cond_wake_all(pthread_cond_t* c) { pthread_cond_broadcast(c); }
void ahoy_std_cond_destroy(pthread_cond_t* c) { pthread_cond_destroy(c); }
#endif

intptr_t ahoy_std_mutex_new(void) {
    AhoyStdMutex* m = (AhoyStdMutex*)calloc(1, sizeof(AhoyStdMutex));
    if (!m) return 0;
    ahoy_std_lock_init(&m->lock);
    return (intptr_t)m;
}
void ahoy_std_mutex_lock(intptr_t h) { if (h) ahoy_std_lock_acquire(&((AhoyStdMutex*)h)->lock); }
void ahoy_std_mutex_unlock(intptr_t h) { if (h) ahoy_std_lock_release(&((AhoyStdMutex*)h)->lock); }
int ahoy_std_mutex_trylock(intptr_t h) {
    if (!h) return 0;
#ifdef _WIN32
    return TryEnterCriticalSection(&((AhoyStdMutex*)h)->lock) ? 1 : 0;
#else
    return pthread_mutex_trylock(&((AhoyStdMutex*)h)->lock) == 0 ? 1 : 0;
#endif
}
void ahoy_std_mutex_free(intptr_t h) {
    if (!h) return;
    AhoyStdMutex* m = (AhoyStdMutex*)h;
    ahoy_std_lock_destroy(&m->lock);
    free(m);
}

intptr_t ahoy_std_atomic_new(long long initial) {
    AhoyStdAtomic* a = (AhoyStdAtomic*)calloc(1, sizeof(AhoyStdAtomic));
    if (!a) return 0;
    ahoy_std_lock_init(&a->lock);
    a->value = initial;
    return (intptr_t)a;
}
long long ahoy_std_atomic_load(intptr_t h) {
    if (!h) return 0;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_acquire(&a->lock);
    long long v = a->value;
    ahoy_std_lock_release(&a->lock);
    return v;
}
void ahoy_std_atomic_store(intptr_t h, long long v) {
    if (!h) return;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_acquire(&a->lock);
    a->value = v;
    ahoy_std_lock_release(&a->lock);
}
long long ahoy_std_atomic_add(intptr_t h, long long delta) {
    if (!h) return 0;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_acquire(&a->lock);
    a->value += delta;
    long long v = a->value;
    ahoy_std_lock_release(&a->lock);
    return v;
}
long long ahoy_std_atomic_sub(intptr_t h, long long delta) { return ahoy_std_atomic_add(h, -delta); }
long long ahoy_std_atomic_exchange(intptr_t h, long long v) {
    if (!h) return 0;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_acquire(&a->lock);
    long long old = a->value;
    a->value = v;
    ahoy_std_lock_release(&a->lock);
    return old;
}
int ahoy_std_atomic_compare_exchange(intptr_t h, long long expected, long long desired) {
    if (!h) return 0;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_acquire(&a->lock);
    int ok = 0;
    if (a->value == expected) { a->value = desired; ok = 1; }
    ahoy_std_lock_release(&a->lock);
    return ok;
}
void ahoy_std_atomic_free(intptr_t h) {
    if (!h) return;
    AhoyStdAtomic* a = (AhoyStdAtomic*)h;
    ahoy_std_lock_destroy(&a->lock);
    free(a);
}

intptr_t ahoy_std_channel_new(int capacity) {
    if (capacity < 1) capacity = 1;
    AhoyStdChannel* c = (AhoyStdChannel*)calloc(1, sizeof(AhoyStdChannel));
    if (!c) return 0;
    c->data = (long long*)calloc((size_t)capacity, sizeof(long long));
    if (!c->data) { free(c); return 0; }
    c->cap = capacity;
    ahoy_std_lock_init(&c->lock);
    ahoy_std_cond_init(&c->cv);
    return (intptr_t)c;
}
int ahoy_std_channel_send(intptr_t h, long long value) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    while (c->count >= c->cap && !c->closed) ahoy_std_cond_wait(&c->cv, &c->lock);
    if (c->closed) { ahoy_std_lock_release(&c->lock); return 0; }
    c->data[c->tail] = value;
    c->tail = (c->tail + 1) % c->cap;
    c->count++;
    ahoy_std_cond_wake_all(&c->cv);
    ahoy_std_lock_release(&c->lock);
    return 1;
}
int ahoy_std_channel_try_send(intptr_t h, long long value) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    if (c->closed || c->count >= c->cap) { ahoy_std_lock_release(&c->lock); return 0; }
    c->data[c->tail] = value;
    c->tail = (c->tail + 1) % c->cap;
    c->count++;
    ahoy_std_cond_wake_all(&c->cv);
    ahoy_std_lock_release(&c->lock);
    return 1;
}
long long ahoy_std_channel_recv(intptr_t h) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    while (c->count == 0 && !c->closed) ahoy_std_cond_wait(&c->cv, &c->lock);
    if (c->count == 0) { ahoy_std_lock_release(&c->lock); return 0; }
    long long v = c->data[c->head];
    c->head = (c->head + 1) % c->cap;
    c->count--;
    c->last = v;
    c->has_last = 1;
    ahoy_std_cond_wake_all(&c->cv);
    ahoy_std_lock_release(&c->lock);
    return v;
}
int ahoy_std_channel_try_recv(intptr_t h) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    if (c->count == 0) { ahoy_std_lock_release(&c->lock); return 0; }
    long long v = c->data[c->head];
    c->head = (c->head + 1) % c->cap;
    c->count--;
    c->last = v;
    c->has_last = 1;
    ahoy_std_cond_wake_all(&c->cv);
    ahoy_std_lock_release(&c->lock);
    return 1;
}
long long ahoy_std_channel_last(intptr_t h) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    long long v = c->has_last ? c->last : 0;
    ahoy_std_lock_release(&c->lock);
    return v;
}
void ahoy_std_channel_close(intptr_t h) {
    if (!h) return;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    c->closed = 1;
    ahoy_std_cond_wake_all(&c->cv);
    ahoy_std_lock_release(&c->lock);
}
int ahoy_std_channel_len(intptr_t h) {
    if (!h) return 0;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    int n = c->count;
    ahoy_std_lock_release(&c->lock);
    return n;
}
int ahoy_std_channel_is_closed(intptr_t h) {
    if (!h) return 1;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_lock_acquire(&c->lock);
    int v = c->closed;
    ahoy_std_lock_release(&c->lock);
    return v;
}
void ahoy_std_channel_free(intptr_t h) {
    if (!h) return;
    AhoyStdChannel* c = (AhoyStdChannel*)h;
    ahoy_std_cond_destroy(&c->cv);
    ahoy_std_lock_destroy(&c->lock);
    free(c->data);
    free(c);
}
`

func (gen *CodeGenerator) writeConcurrencyStdlibHelpers() {
	if len(gen.concurrencyBuiltins) == 0 {
		return
	}
	gen.funcDecls.WriteString("// Mutex / Atomic / Channel runtime\n")
	gen.funcDecls.WriteString(concurrencyStdlibC)
	gen.funcDecls.WriteString("\n")
}

func concurrencyBuiltinProto(name string) string {
	switch name {
	case "mutex_new":
		return "intptr_t ahoy_std_mutex_new(void);\n"
	case "mutex_lock":
		return "void ahoy_std_mutex_lock(intptr_t h);\n"
	case "mutex_unlock":
		return "void ahoy_std_mutex_unlock(intptr_t h);\n"
	case "mutex_trylock":
		return "int ahoy_std_mutex_trylock(intptr_t h);\n"
	case "mutex_free":
		return "void ahoy_std_mutex_free(intptr_t h);\n"
	case "atomic_new":
		return "intptr_t ahoy_std_atomic_new(long long initial);\n"
	case "atomic_load":
		return "long long ahoy_std_atomic_load(intptr_t h);\n"
	case "atomic_store":
		return "void ahoy_std_atomic_store(intptr_t h, long long v);\n"
	case "atomic_add":
		return "long long ahoy_std_atomic_add(intptr_t h, long long delta);\n"
	case "atomic_sub":
		return "long long ahoy_std_atomic_sub(intptr_t h, long long delta);\n"
	case "atomic_exchange":
		return "long long ahoy_std_atomic_exchange(intptr_t h, long long v);\n"
	case "atomic_compare_exchange":
		return "int ahoy_std_atomic_compare_exchange(intptr_t h, long long expected, long long desired);\n"
	case "atomic_free":
		return "void ahoy_std_atomic_free(intptr_t h);\n"
	case "channel_new":
		return "intptr_t ahoy_std_channel_new(int capacity);\n"
	case "channel_send":
		return "int ahoy_std_channel_send(intptr_t h, long long value);\n"
	case "channel_try_send":
		return "int ahoy_std_channel_try_send(intptr_t h, long long value);\n"
	case "channel_recv":
		return "long long ahoy_std_channel_recv(intptr_t h);\n"
	case "channel_try_recv":
		return "int ahoy_std_channel_try_recv(intptr_t h);\n"
	case "channel_last":
		return "long long ahoy_std_channel_last(intptr_t h);\n"
	case "channel_close":
		return "void ahoy_std_channel_close(intptr_t h);\n"
	case "channel_len":
		return "int ahoy_std_channel_len(intptr_t h);\n"
	case "channel_is_closed":
		return "int ahoy_std_channel_is_closed(intptr_t h);\n"
	case "channel_free":
		return "void ahoy_std_channel_free(intptr_t h);\n"
	}
	return ""
}
