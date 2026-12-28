package system

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fixtureAsset(a app, filename string, data []byte) asset {
	return asset{URL: "https://github.com/" + repos[a.name] + "/releases/download/v2.0.0/" + filename, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}
}

func TestOllamaPrefetchedArchive(t *testing.T) {
	for _, scenario := range []string{"valid", "stale", "linked", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			var out bytes.Buffer
			a := bundleFixture(t, "ollama", &out)
			const filename = "ollama-linux-amd64.tar.zst"
			src := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "update-all", "ollama", filename)
			if err := os.MkdirAll(filepath.Dir(src), 0700); err != nil {
				t.Fatal(err)
			}
			body := "original"
			if scenario == "stale" {
				body = "altered"
			} else if scenario == "oversized" {
				body = "original+more"
			}
			if err := os.WriteFile(src, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if scenario == "linked" {
				if err := os.Link(src, src+".keep"); err != nil {
					t.Fatal(err)
				}
			}
			executable(t, a.bin, "curl", "exit 4")
			item := fixtureAsset(a, filename, []byte("original"))
			got, err := a.githubAsset("2.0.0", []asset{item}, filename, 8)
			if scenario == "valid" {
				if err != nil || file(src) || verifyDigest(got, item.Digest) != nil || strings.Contains(out.String(), "Downloading") {
					t.Fatal(got, err, out.String())
				}
			} else if err == nil || !strings.Contains(out.String(), "Downloading") || file(src) != (scenario != "stale") {
				t.Fatal(scenario, got, err, out.String())
			}
		})
	}
}

func TestBundleReleaseGuards(t *testing.T) {
	for _, name := range []string{"vicinae", "ollama"} {
		for _, scenario := range []string{"check-only", "duplicate", "untrusted", "missing", "busy", "checksum", "custom"} {
			t.Run(name+"/"+scenario, func(t *testing.T) {
				var out bytes.Buffer
				a := bundleFixture(t, name, &out)
				names, err := a.bundleNames()
				if err != nil {
					t.Fatal(err)
				}
				item := fixtureAsset(a, names[0], []byte("original"))
				assets := []asset{item}
				executable(t, a.bin, "curl", `
while [ "$1" != -o ]; do shift; done
echo altered > "$2"`)
				expected := "Manual update via "
				switch scenario {
				case "duplicate":
					assets = append(assets, item)
				case "missing":
					assets = nil
				case "untrusted":
					assets[0].URL = "https://example.org/" + names[0]
				case "busy":
					if name == "ollama" {
						executable(t, a.bin, "ss", "echo active")
						expected = "Ollama in use"
					} else {
						if err := os.MkdirAll(filepath.Join(a.proc, "88"), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(a.proc, "88/comm"), []byte("vicinae-server"), 0600); err != nil {
							t.Fatal(err)
						}
						expected = "app running"
					}
				case "custom":
					if name == "ollama" {
						executable(t, a.root, "models/data", "exit 0")
					} else {
						if err := os.Rename(a.root+"/AppRun", a.root+"/Other"); err != nil {
							t.Fatal(err)
						}
					}
				case "checksum":
					expected = "SHA-256 mismatch"
				case "check-only":
					expected = "Check only"
				}
				err = a.upgradeBundle(installed{version: "1.2.3"}, "2.0.0", assets, scenario == "check-only")
				if (err != nil) != (scenario == "checksum") || !strings.Contains(out.String()+fmt.Sprint(err), expected) {
					t.Fatal(err, out.String(), expected)
				}
				if file(filepath.Join(a.work, names[0])) != (scenario == "checksum") {
					t.Fatal("unexpected download state")
				}
				if err := a.verifyBinary(a.launcher(), "1.2.3"); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func ollamaLayer(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func TestOllamaLayerSelection(t *testing.T) {
	var out bytes.Buffer
	a := bundleFixture(t, "ollama", &out)
	for _, dir := range []string{"cuda_v13", "mlx_cuda_v13", "vulkan"} {
		executable(t, a.root, dir+"/lib.so", "exit 0")
	}
	names, err := a.bundleNames()
	if err != nil || len(names) != 2 || names[1] != "ollama-linux-"+runtime.GOARCH+"-mlx.tar.zst" {
		t.Fatal(err, names)
	}
	data := [][]byte{
		ollamaLayer(t, map[string]string{
			"./bin/ollama":                     "#!/bin/sh\necho client version is 2.0.0\n",
			"./lib/ollama/GO_LICENSE":          "license",
			"./lib/ollama/CPP_HTTPLIB_LICENSE": "license",
			"./lib/ollama/XGRAMMAR_NOTICE":     "notice",
			"./lib/ollama/llama-quantize":      "tool",
			"./lib/ollama/llama-server":        "runner",
			"./lib/ollama/libggml.so":          "cpu",
			"./lib/ollama/cuda_v13/lib.so":     "cuda",
			"./lib/ollama/vulkan/lib.so":       "vulkan",
		}),
		ollamaLayer(t, map[string]string{"lib/ollama/mlx_cuda_v13/lib.so": "mlx", "lib/ollama/include/header.h": "header"}),
	}
	var assets []asset
	for i, filename := range names {
		assets = append(assets, fixtureAsset(a, filename, data[i]))
		if err := os.WriteFile(filepath.Join(a.work, filename+".raw"), data[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	executable(t, a.bin, "curl", `
while [ "$1" != -o ];do shift;done
cp "$2.raw" "$2"`)
	executable(t, a.bin, "zstd", `[ "$1 $2 $3" = "-q -dc --" ];cat "$4"`)
	if err := a.upgradeBundle(installed{version: "1.2.3"}, "2.0.0", assets[:1], false); err != nil || !strings.Contains(out.String(), "Manual update via") || strings.Contains(out.String(), "Downloading") {
		t.Fatal(err, out.String())
	}
	target, err := a.stageOllama("2.0.0", assets, names)
	if err != nil {
		t.Fatal(err, out.String())
	}
	if err := a.verifyBinary(filepath.Join(target, "bin/ollama"), "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(target, "lib/ollama/vulkan"), filepath.Join(target, "old-vulkan")); err != nil {
		t.Fatal(err)
	}
	if err := preserveBackends(a.root, filepath.Join(target, "lib/ollama")); err == nil {
		t.Fatal("lost Vulkan support")
	}
}

func TestOllamaBundlesRejectsUserData(t *testing.T) {
	for _, name := range []string{"models/manifest", "config/settings.json", "custom/extension.so", "settings.json", "CUSTOM_LICENSE", "CUSTOM_NOTICE", "llama-custom", "GO_LICENSE/data"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			executable(t, root, "libggml-base.so", "exit 1")
			executable(t, root, name, "exit 1")
			top, _, _ := strings.Cut(name, "/")
			if _, err := ollamaBundles(root); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", top)) {
				t.Fatalf("expected a diagnostic naming %q, got %v", top, err)
			}
		})
	}
}
