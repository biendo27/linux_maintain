//go:build linux && cgo

package storage

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>

// ABI from ostree-repo.h. Keep libostree optional, including its development headers.
typedef struct {
    int count;
    uint64_t bytes;
    char digest[65];
} Preview;

typedef struct { char checksum[65]; int type; } Object;
static int compareObjects(const void *a, const void *b) {
    return memcmp(a, b, sizeof(Object));
}

#define LOAD(name, ret, args) static ret (*name) args
LOAD(g_cancellable_new, void*, (void));
LOAD(g_cancellable_cancel, void, (void*));
LOAD(g_object_unref, void, (void*));
LOAD(g_hash_table_unref, void, (void*));
LOAD(g_hash_table_get_keys_as_array, void**, (void*, unsigned*));
LOAD(g_hash_table_contains, int, (void*, void*));
LOAD(g_compute_checksum_for_data, char*, (int, const void*, size_t));
LOAD(g_free, void, (void*));
LOAD(ostree_repo_open_at, void*, (int, const char*, void*, void*));
LOAD(ostree_repo_lock_push, int, (void*, int, void*, void*));
LOAD(ostree_repo_lock_pop, int, (void*, int, void*, void*));
LOAD(ostree_repo_traverse_new_reachable, void*, (void));
LOAD(ostree_repo_traverse_reachable_refs, int, (void*, unsigned, void*, void*, void*));
LOAD(ostree_repo_list_objects, int, (void*, int, void**, void*, void*));
LOAD(ostree_object_name_deserialize, void, (void*, const char**, int*));
LOAD(ostree_repo_query_object_storage_size, int, (void*, int, const char*, uint64_t*, void*, void*));
LOAD(ostree_repo_prune, int, (void*, int, int, int*, int*, uint64_t*, void*, void*));

static int loadOstree(void) {
    void *lib = dlopen("libostree-1.so.1", RTLD_NOW | RTLD_LOCAL);
    if (!lib) return 0;
#define BIND(name) if (!(name = dlsym(lib, #name))) return 0
    BIND(g_cancellable_new);
    BIND(g_cancellable_cancel);
    BIND(g_object_unref);
    BIND(g_hash_table_unref);
    BIND(g_hash_table_get_keys_as_array);
    BIND(g_hash_table_contains);
    BIND(g_compute_checksum_for_data);
    BIND(g_free);
    BIND(ostree_repo_open_at);
    BIND(ostree_repo_lock_push);
    BIND(ostree_repo_lock_pop);
    BIND(ostree_repo_traverse_new_reachable);
    BIND(ostree_repo_traverse_reachable_refs);
    BIND(ostree_repo_list_objects);
    BIND(ostree_object_name_deserialize);
    BIND(ostree_repo_query_object_storage_size);
    BIND(ostree_repo_prune);
    return 1;
}

static void *newCancel(void) { return g_cancellable_new(); }
static void cancelScan(void *c) { g_cancellable_cancel(c); }
static void freeCancel(void *c) { g_object_unref(c); }

// NO_PRUNE can still discard temporary data and static deltas. Traverse
// refs and measure the complement directly, at Flatpak's depth of zero.
static int inspectRepo(int fd, Preview *result, const Preview *selected, void *cancel) {
    enum { EXCLUSIVE = 1, REFS_ONLY = 2, ALL_NO_PARENTS = 4 | 8, SHA256 = 2 };
    void *repo = ostree_repo_open_at(fd, ".", cancel, NULL);
    if (!repo) return 0;
    int ok = 0, locked = ostree_repo_lock_push(repo, EXCLUSIVE, cancel, NULL);
    void *reachable = ostree_repo_traverse_new_reachable(), *all = NULL;
    void **keys = NULL;
    Object *unused = NULL;
    unsigned n = 0;
    if (!locked || !ostree_repo_traverse_reachable_refs(repo, 0, reachable, cancel, NULL) ||
        !ostree_repo_list_objects(repo, ALL_NO_PARENTS, &all, cancel, NULL)) goto out;
    keys = g_hash_table_get_keys_as_array(all, &n);
    unused = calloc(n ? n : 1, sizeof(Object));
    if (!unused || n > INT32_MAX) goto out;
    for (unsigned i = 0; i < n; i++) {
        if (g_hash_table_contains(reachable, keys[i])) continue;
        const char *name;
        uint64_t size;
        Object *obj = &unused[result->count++];
        ostree_object_name_deserialize(keys[i], &name, &obj->type);
        if (strlen(name) != 64 ||
            !ostree_repo_query_object_storage_size(repo, obj->type, name, &size, cancel, NULL) ||
            size > INT64_MAX - result->bytes) goto out;
        memcpy(obj->checksum, name, 64);
        result->bytes += size;
    }
    qsort(unused, result->count, sizeof(Object), compareObjects);
    char *digest = g_compute_checksum_for_data(SHA256, unused, result->count * sizeof(Object));
    if (!digest) goto out;
    memcpy(result->digest, digest, sizeof(result->digest));
    g_free(digest);
    if (!selected) ok = 1;
    else if (selected->count == result->count && selected->bytes == result->bytes &&
             !strcmp(selected->digest, result->digest)) {
        int total, removed;
        uint64_t bytes;
        ok = ostree_repo_prune(repo, REFS_ONLY, 0, &total, &removed, &bytes, cancel, NULL)
             && removed == result->count && bytes == result->bytes;
    }
out:
    free(unused);
    g_free(keys);
    if (all) g_hash_table_unref(all);
    g_hash_table_unref(reachable);
    if (locked) ostree_repo_lock_pop(repo, EXCLUSIVE, NULL, NULL);
    g_object_unref(repo);
    return ok;
}
*/
import "C"

import (
	"context"
	"os"
	"sync"
)

var haveOstree = sync.OnceValue(func() bool { return C.loadOstree() != 0 })

type flatpakPreview = C.Preview

func inspectFlatpak(ctx context.Context, repo *os.File, selected *flatpakPreview) (flatpakPreview, bool) {
	var p flatpakPreview
	if ctx.Err() != nil || !haveOstree() {
		return p, false
	}
	cancel := C.newCancel()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		C.cancelScan(cancel)
		close(done)
	})
	ok := C.inspectRepo(C.int(repo.Fd()), &p, selected, cancel) != 0
	if !stop() {
		<-done
	}
	C.freeCancel(cancel)
	return p, ok && ctx.Err() == nil
}
