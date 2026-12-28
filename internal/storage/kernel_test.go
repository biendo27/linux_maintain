package storage

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type automaticKernelRun struct {
	*packageRun
	home, mode string
}

func (r *automaticKernelRun) Home() string             { return r.home }
func (r *automaticKernelRun) Mode() string             { return r.mode }
func (r *automaticKernelRun) Context() context.Context { return r.t.Context() }
func (r *automaticKernelRun) Step(_ string, cmd []string, _ int, opt ...api.Options) bool {
	if r.renewed || len(opt) != 1 || !opt[0].NoRetry || r.step != "" {
		r.t.Fatal(cmd, opt)
	}
	r.step = strings.Join(cmd, " ")
	return true
}
func (r *automaticKernelRun) Probe(cmd []string, timeout int, env ...string) (string, bool) {
	if cmd[0] == "/usr/bin/stat" && !slices.Equal(cmd[1:], []string{
		"-c", "%f %u %s", "--",
		"/boot/vmlinuz-6.12.122+deb13-amd64", "/boot/initrd.img-6.12.122+deb13-amd64", "/usr/lib/modules/6.12.122+deb13-amd64/modules.dep",
		"/boot/vmlinuz-6.12.121+deb13-amd64", "/boot/initrd.img-6.12.121+deb13-amd64", "/usr/lib/modules/6.12.121+deb13-amd64/modules.dep",
	}) {
		r.t.Fatal(cmd)
	}
	return r.packageRun.Probe(cmd, timeout, env...)
}

func TestAutomaticKernelScan(t *testing.T) {
	const running = "6.12.122+deb13-amd64"
	const previous = "6.12.121+deb13-amd64"
	const target = "linux-image-6.12.74+deb13+1-amd64"
	const packages = "linux-image-" + running + "\tii \t6.12.122-1\t1000\n" +
		"linux-image-" + previous + "\tii \t6.12.121-1\t1000\n" +
		"linux-image-6.12.73+deb13-amd64\thi \t6.12.73-1\t1000\n" +
		target + "\tii \t6.12.74-2\t1000"
	const boot = "81a4 0 500"
	const plan = "Remv " + target + " [6.12.74-2]"
	r := &automaticKernelRun{packageRun: packageFixture(t, "dpkg-query"), home: t.TempDir()}
	r.data["/usr/bin/uname"] = running
	r.data["/usr/bin/dpkg-query"] = packages
	r.data["/usr/bin/apt-get"] = plan
	good := strings.Repeat(boot+"\n", 5) + boot
	r.data["/usr/bin/stat"] = good
	scan := func() Report { return Scan(r, r.home, true) }
	r.mode = "clean"
	if report := scan(); len(report.Auto) != 0 || len(report.Choices) != 1 {
		t.Fatal(report)
	}
	for _, mode := range []string{"auto", "full"} {
		r.mode = mode
		p := scan()
		if len(p.Auto) != 1 || !p.Auto[0].Automatic || p.Auto[0].Key != "kernel-"+target || len(p.Choices) != 0 || r.renewed || r.step != "" {
			t.Fatal(mode, p)
		}
	}
	apply := scan().Auto[0].Apply
	if p := Scan(r, r.home, false); len(p.Auto) != 0 || len(p.Choices) != 0 {
		t.Fatal(p)
	}
	for _, bad := range []string{"", "a1ff 0 100", "81a4 0 0", "81a4 1000 10", "81b6 0 100", "error"} {
		r.data["/usr/bin/stat"] = strings.Repeat(boot+"\n", 5) + bad
		if len(scan().Auto) != 0 || apply() == nil || r.step != "" {
			t.Fatal("accepted unverified fallback", bad)
		}
	}
	r.data["/usr/bin/stat"] = good
	r.data["/usr/bin/uname"] = previous
	if len(scan().Auto) != 0 || apply() == nil {
		t.Fatal("automatic removal before booting newest release")
	}
	r.data["/usr/bin/uname"] = running
	r.data["/usr/bin/apt-get"] = plan + "\nRemv unrelated"
	if apply() == nil || r.step != "" {
		t.Fatal("unrelated package removal")
	}
	r.data["/usr/bin/apt-get"] = plan
	if err := apply(); err != nil || r.renewed || r.step != "/usr/bin/sudo -n /usr/bin/env DEBIAN_FRONTEND=noninteractive /usr/bin/dpkg --remove "+target {
		t.Fatal(err, r.step, r.renewed)
	}
}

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
	if items := kernelItems(r, false, false); len(items) != 1 || items[0].Apply != nil {
		t.Fatal(items)
	}
	items := kernelItems(r, true, false)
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
	if err := items[0].Apply(); err != nil || r.step != "/usr/bin/sudo -n /usr/bin/env DEBIAN_FRONTEND=noninteractive /usr/bin/dpkg --remove "+target {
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
	items := kernelItems(r, true, false)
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
		if replacement != "" && len(kernelItems(r, true, false)) != 2 {
			t.Fatal("unsafe header pair")
		}
	}
	r.data[query] = packages
	if err := apply(); err != nil || r.step != "/usr/bin/sudo -n /usr/bin/env DEBIAN_FRONTEND=noninteractive /usr/bin/dpkg --remove "+headers+" "+image {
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
	items := kernelItems(r, false, false)
	if len(items) != 1 || items[0].Key != "kernel-linux-image-6.12.74+deb13+1-amd64" {
		t.Fatal(items)
	}
}
