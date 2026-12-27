//go:build !linux || !cgo

package storage

import "github.com/biendo27/linux_maintain/internal/api"

func previewFlatpak(api.Run, string, *Item) bool { return false }
