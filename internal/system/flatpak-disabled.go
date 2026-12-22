//go:build !linux || !cgo

package system

import "errors"

func unusedFlatpak(user bool) (int, error) {
	return 0, errors.New("Flatpak inventory requires a Linux build with cgo")
}
