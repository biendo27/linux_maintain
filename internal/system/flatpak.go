//go:build linux && cgo

package system

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>

// The CLI has no unused-only dry run. Load only the read-only query in
// a short-lived child, so no uninstall transaction can be started.
typedef struct { void **pdata; unsigned int len; } RefArray;
typedef void *(*OpenInstallation)(void *, void *);
typedef RefArray *(*ListUnused)(void *, const char *, void *, void *);
typedef void (*Unref)(void *);

static long unused_count(int user) {
    void *lib = dlopen("libflatpak.so.0", RTLD_NOW | RTLD_LOCAL);
    if (!lib) return -1;
    OpenInstallation open = dlsym(lib, user ? "flatpak_installation_new_user" : "flatpak_installation_new_system");
    ListUnused list = dlsym(lib, "flatpak_installation_list_unused_refs");
    Unref release = dlsym(lib, "g_object_unref");
    Unref release_array = dlsym(lib, "g_ptr_array_unref");
    if (!open || !list || !release || !release_array) return -1;
    void *installation = open(NULL, NULL);
    if (!installation) return -1;
    RefArray *refs = list(installation, NULL, NULL, NULL);
    long count = -1;
    if (refs) {
        count = refs->len;
        release_array(refs);
    }
    release(installation);
    return count;
}

*/
import "C"
import "errors"

func unusedFlatpak(user bool) (int, error) {
	var flag C.int
	if user {
		flag = 1
	}
	count := int(C.unused_count(flag))
	if count < 0 {
		return 0, errors.New("unable to query unused Flatpak refs")
	}
	return count, nil
}
