package storage

import (
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

// Limit comparison to versioned images matching the running flavour. Unknown
// naming schemes, meta packages, debug packages and other flavours stay intact.
var kernelRelease = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9]+)|(\+deb[0-9]+)(?:\+([0-9]+))?)?(-[a-z][a-z0-9-]*)$`)

type kernelImage struct {
	name, version, headers string
	release                [5]uint32
	bytes                  int64
	held                   bool
}

func kernelInventory(r api.Run) []kernelImage {
	running, ok := r.Probe([]string{"/usr/bin/uname", "-r"}, 5)
	current := kernelRelease.FindStringSubmatch(running)
	if !ok || current == nil {
		return nil
	}
	const format = "-f=${Package}\\t${db:Status-Abbrev}\\t${Version}\\t${Installed-Size}\\n"
	// Use a single glob so hosts without headers still return image records.
	out, ok := r.Probe([]string{"/usr/bin/dpkg-query", "-W", format, "linux-[ih]*"}, 20, "LC_ALL=C")
	if !ok {
		return nil
	}
	var images []kernelImage
	headers := make(map[string]kernelImage)
	found := false
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) >= 2 && (strings.HasPrefix(f[1], "rc") || strings.HasPrefix(f[1], "un") || strings.HasPrefix(f[1], "pn")) {
			continue
		}
		if len(f) != 4 {
			return nil
		}
		release, image := strings.CutPrefix(f[0], "linux-image-")
		if !image {
			var header bool
			release, header = strings.CutPrefix(f[0], "linux-headers-")
			if !header {
				continue
			}
		}
		match := kernelRelease.FindStringSubmatch(release)
		if match == nil || match[5] != current[5] || match[7] != current[7] {
			continue
		}
		if f[1] != "ii " && f[1] != "hi " {
			return nil
		}
		kib, err := strconv.ParseUint(f[3], 10, 52)
		if err != nil || kib == 0 || f[2] == "" {
			return nil
		}
		k := kernelImage{name: f[0], version: f[2], bytes: int64(kib) * 1024, held: f[1] == "hi "}
		if !image {
			if _, dup := headers[release]; dup {
				return nil
			}
			headers[release] = k
			continue
		}
		for i, part := range []string{match[1], match[2], match[3], match[4], match[6]} {
			if part == "" {
				continue
			}
			n, err := strconv.ParseUint(part, 10, 32)
			if err != nil {
				return nil
			}
			k.release[i] = uint32(n)
		}
		found = found || release == running
		images = append(images, k)
	}
	if !found || len(images) < 3 {
		return nil
	}
	slices.SortFunc(images, func(a, b kernelImage) int { return slices.Compare(b.release[:], a.release[:]) })
	// Keep the newest two distinct versions in addition to the running one.
	for i := 1; i < len(images); i++ {
		if images[i].release == images[i-1].release {
			return nil
		}
	}
	var candidates []kernelImage
	for _, k := range images[2:] {
		if k.held || k.name == "linux-image-"+running {
			continue
		}
		if h, ok := headers[strings.TrimPrefix(k.name, "linux-image-")]; ok {
			if h.held || h.version != k.version {
				continue
			}
			k.headers = h.name
			k.bytes += h.bytes
		}
		candidates = append(candidates, k)
	}
	return candidates
}

func (k kernelImage) packages() []string {
	if k.headers != "" {
		return []string{k.headers, k.name}
	}
	return []string{k.name}
}

func kernelItems(r api.Run, sudo bool) []Item {
	if _, err := exec.LookPath("dpkg-query"); err != nil {
		return nil
	}
	var items []Item
	for _, k := range kernelInventory(r) {
		item := Item{Key: "kernel-" + k.name, Label: "Kernel " + strings.Join(k.packages(), " + "), Detail: "Older kernel · installed size", Bytes: k.bytes}
		if sudo {
			item.Apply = func() error { return k.remove(r) }
		}
		items = append(items, item)
	}
	return items
}

func (k kernelImage) remove(r api.Run) error {
	if !r.Renew() {
		return errors.New("sudo unavailable")
	}
	packages := k.packages()
	apt := []string{"/usr/bin/apt-get", "--simulate", "-qq", "-o", "APT::Get::Show-User-Simulation-Note=false", "-o", "APT::Get::AutomaticRemove=false", "--no-download", "remove"}
	// Quiet simulation emits only package actions. Reject extra lines, even
	// configuration of an unrelated package, and require the scanned version.
	out, ok := r.Probe(append(apt, packages...), 45, "LC_ALL=C", "APT_CONFIG=/dev/null")
	var expected []string
	for _, pkg := range packages {
		expected = append(expected, "Remv "+pkg+" ["+k.version+"]")
	}
	actual := strings.Split(out, "\n")
	slices.Sort(actual)
	slices.Sort(expected)
	if !ok || !slices.Equal(actual, expected) {
		return errors.New("APT could not confirm removal of only the selected kernel packages")
	}
	if !slices.Contains(kernelInventory(r), k) {
		return errors.New("kernel inventory changed or unavailable")
	}
	// dpkg can refuse changed dependencies, but cannot expand the selection
	// into a different APT removal transaction. Keep normal kernel triggers.
	if !r.Step("Remove "+k.name, append([]string{"/usr/bin/sudo", "-n", "/usr/bin/dpkg", "--remove"}, packages...), 600, api.Options{NoRetry: true}) {
		return errors.New("kernel image removal failed")
	}
	return nil
}
