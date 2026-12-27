package system

import (
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func (a app) upgradeDiscord(local installed, latest string, check bool) error {
	if check {
		fmt.Fprintln(a.out, "Check only (official Discord .deb available)")
		return nil
	}
	if !a.desktopIdle() {
		fmt.Fprintln(a.out, "Skipped (app running or process visibility limited)")
		return nil
	}
	path := filepath.Join(a.work, "Discord.deb")
	if err := a.fetchDiscord(path, local, latest); err != nil {
		fmt.Fprintln(a.out, "Manual update via https://discord.com/download (cannot verify Discord package)")
		return err
	}
	return a.install(path, local, latest)
}

func (a app) fetchDiscord(path string, local installed, latest string) error {
	url := "https://stable.dl2.discordapp.net/distro/app/stable/linux/x64/" + latest + "/Discord.deb"
	if !discordURL.MatchString(url) {
		return errors.New("Unrecognized Discord release URL")
	}
	// Authenticate the exact CDN endpoint with HTTPS. Do not follow redirects.
	response, err := a.output("curl", "-q", "-fsS", "--proto", "=https", "--connect-timeout", "10",
		"--max-time", "240", "--max-filesize", "300000000", "-o", path,
		"-w", "%{http_code}|%{url_effective}|%header{x-goog-hash}", url)
	if err != nil {
		return err
	}
	checksum, ok := strings.CutPrefix(response, "200|"+url+"|md5=")
	if !ok || checksum == "" {
		return errors.New("Unexpected Discord download response or missing checksum")
	}
	// The CDN's MD5 detects transfer corruption only. It is not a signature.
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if base64.StdEncoding.EncodeToString(h.Sum(nil)) != checksum {
		return errors.New("Discord download checksum mismatch")
	}
	if err := a.checkDeb(path, local, latest); err != nil {
		return err
	}
	// Stream the entire data archive without unpacking or executing scripts.
	return toolError("dpkg-deb", a.command("dpkg-deb", "--contents", path).Run())
}
