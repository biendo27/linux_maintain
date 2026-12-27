package storage

import (
	"strings"
	"testing"
)

func TestKernelProtectionAndSimulation(t *testing.T) {
	const query = "/usr/bin/dpkg-query"
	const apt = "/usr/bin/apt-get"
	const target = "linux-image-6.1.0-9-amd64"
	const plan = "Remv " + target + " [6.1.31-1]"
	const packages = "linux-image-6.1.0-10-amd64\tii \t6.1.32-1\t1100\n" +
		"linux-image-6.1.0-11-amd64\tii \t6.1.33-1\t1100\n" +
		"linux-image-6.1.0-8-amd64\tii \t6.1.30-1\t1100\n" +
		"linux-image-6.1.0-7-amd64\thi \t6.1.29-1\t1100\n" +
		"linux-image-6.1.0-6-amd64\trc \t6.1.28-1\t1100\n" +
		"linux-image-6.1.0-6-cloud-amd64\tii \t6.1.28-1\t1100\n" +
		"linux-image-amd64\tii \t6.1.33-1\t1100\n" +
		"linux-headers-6.1.0-1-amd64\tii \t6.1.30-1\t1100\n" +
		target + "\tii \t6.1.31-1\t1000"
	r := packageFixture(t, "dpkg-query")
	r.data[query] = packages
	r.data["/usr/bin/uname"] = "6.1.0-8-amd64"
	if items := kernelItems(r, false); len(items) != 1 || items[0].Apply != nil {
		t.Fatal(items)
	}
	items := kernelItems(r, true)
	if len(items) != 1 || items[0].Key != "kernel-"+target || items[0].Bytes != 1024000 || items[0].Apply == nil || r.renewed {
		t.Fatal(items)
	}
	for _, out := range []string{"", plan + "\nInst other", plan + "\nRemv other", plan + "\nConf other", plan + "\nPurg other", plan + "0"} {
		r.data[apt] = out
		if items[0].Apply() == nil || r.step != "" {
			t.Fatal(out)
		}
	}
	r.data[apt] = plan
	for _, changed := range []string{
		strings.Replace(packages, target+"\tii", target+"\thi", 1),
		strings.Replace(packages, "6.1.31-1", "6.1.31-2", 1),
		strings.Replace(packages, "6.1.0-8", "6.1.0-4", 1),
		strings.Replace(packages, "6.1.0-10", "6.1.0-4", 1),
	} {
		r.data[query] = changed
		if items[0].Apply() == nil || r.step != "" {
			t.Fatal(changed)
		}
	}
	r.data[query] = packages
	r.deny = true
	if items[0].Apply() == nil || r.step != "" {
		t.Fatal("sudo unavailable")
	}
	r.deny = false
	if err := items[0].Apply(); err != nil || r.step != "/usr/bin/sudo -n /usr/bin/dpkg --remove "+target {
		t.Fatal(err, r.step)
	}
}

func TestKernelDebianRevisionAndHeaders(t *testing.T) {
	const query = "/usr/bin/dpkg-query"
	const apt = "/usr/bin/apt-get"
	const release = "6.12.74+deb13+1-amd64"
	const image = "linux-image-" + release
	const headers = "linux-headers-" + release
	const headerRow = headers + "\tii \t6.12.74-2\t200\n"
	const packages = "linux-image-6.12.122+deb13-amd64\tii \t6.12.122-1\t1000\n" +
		"linux-image-6.12.121+deb13-amd64\tii \t6.12.121-1\t1000\n" +
		"linux-image-6.12.73+deb13-amd64\tii \t6.12.73-1\t1000\n" +
		"linux-image-6.12.69+deb13-amd64\tii \t6.12.69-1\t1000\n" +
		headerRow + image + "\tii \t6.12.74-2\t1000\n" +
		"linux-headers-6.12.74+deb13+1-common\tii \t6.12.74-2\t500\n" +
		"linux-headers-6.12.74+deb13+1-cloud-amd64\tii \t6.12.74-2\t300"
	const removeHeaders = "Remv " + headers + " [6.12.74-2]"
	const removeImage = "Remv " + image + " [6.12.74-2]"
	const plan = removeHeaders + "\n" + removeImage
	r := packageFixture(t, "dpkg-query")
	r.data["/usr/bin/uname"] = "6.12.122+deb13-amd64"
	r.data[query] = packages
	items := kernelItems(r, true)
	if len(items) != 3 || items[0].Label != "Kernel "+headers+" + "+image || items[0].Bytes != 1200*1024 || items[0].Apply == nil {
		t.Fatal(items)
	}
	apply := items[0].Apply
	for _, out := range []string{removeHeaders, removeImage, plan + "\n" + removeHeaders, plan + "\nRemv linux-headers-6.12.74+deb13+1-common [6.12.74-2]", strings.Replace(plan, "74-2", "74-1", 1)} {
		r.data[apt] = out
		if apply() == nil || r.step != "" {
			t.Fatal(out)
		}
	}
	r.data[apt] = plan
	for _, replacement := range []string{"", strings.Replace(headerRow, "ii ", "hi ", 1), strings.Replace(headerRow, "74-2", "74-1", 1)} {
		r.data[query] = strings.Replace(packages, headerRow, replacement, 1)
		if apply() == nil || r.step != "" {
			t.Fatal(replacement)
		}
		if replacement != "" && len(kernelItems(r, true)) != 2 {
			t.Fatal("unsafe header pair")
		}
	}
	r.data[query] = packages
	if err := apply(); err != nil || r.step != "/usr/bin/sudo -n /usr/bin/dpkg --remove "+headers+" "+image {
		t.Fatal(err, r.step)
	}
}

func TestKernelRevisionOrdering(t *testing.T) {
	r := packageFixture(t, "dpkg-query")
	r.data["/usr/bin/uname"] = "6.12.74+deb13-amd64"
	for _, rev := range []string{"+2", "+10", "", "+1"} {
		r.data["/usr/bin/dpkg-query"] += "linux-image-6.12.74+deb13" + rev + "-amd64\tii \t6.12.74-2\t1000\n"
	}
	r.data["/usr/bin/dpkg-query"] = strings.TrimSpace(r.data["/usr/bin/dpkg-query"])
	items := kernelItems(r, false)
	if len(items) != 1 || items[0].Key != "kernel-linux-image-6.12.74+deb13+1-amd64" {
		t.Fatal(items)
	}
}
