package ui

import (
	"strconv"
	"strings"
)

// A progress indicator may change a single attribute indefinitely without
// resetting the rest. Compact long histories only, keeping independent styles
// (e.g. bold text, foreground, background and underline color) intact.
func compactStyle(history string) string {
	var attrs [108]string
	for seq := range strings.SplitSeq(history, "m") {
		if seq == "" {
			continue
		}
		args := strings.Split(strings.TrimPrefix(seq, "\x1b["), ";")
		for i := 0; i < len(args); i++ {
			arg := args[i]
			code, _, _ := strings.Cut(arg, ":")
			n, err := strconv.Atoi(code)
			if code != "" && err != nil {
				continue
			}
			switch {
			case n == 0:
				clear(attrs[:])
			case n == 22:
				attrs[1], attrs[2] = "", ""
			case n == 23:
				attrs[3], attrs[20] = "", ""
			case n == 6: // SGR 25 disables both slow and rapid blink.
				attrs[5] = arg
			case n >= 24 && n <= 29 && n != 26:
				attrs[n-20] = ""
			case n == 39 || n == 49:
				attrs[n-9] = ""
			case n == 50:
				attrs[26] = ""
			case n == 54:
				attrs[51] = ""
			case n == 55:
				attrs[53] = ""
			case n == 59:
				attrs[58] = ""
			case n == 65:
				attrs[60] = ""
			case n == 75:
				attrs[73] = ""
			case n == 38 || n == 48 || n == 58:
				// In semicolon syntax, palette/RGB values (including 0)
				// are color components, not separate attributes or resets.
				if arg == code && i+1 < len(args) {
					count := 0
					mode, _ := strconv.Atoi(args[i+1])
					switch mode {
					case 2:
						count = 4
					case 5:
						count = 2
					}
					if count == 0 || i+count >= len(args) {
						break
					}
					arg = strings.Join(args[i:i+count+1], ";")
					i += count
				}
				if n == 58 {
					attrs[58] = arg
				} else {
					attrs[n-8] = arg
				}
			case n >= 30 && n <= 37 || n >= 90 && n <= 97:
				attrs[30] = arg
			case n >= 40 && n <= 47 || n >= 100 && n <= 107:
				attrs[40] = arg
			case n >= 10 && n <= 19:
				attrs[10] = arg
			case n == 21:
				attrs[4] = arg
			case n == 51 || n == 52:
				attrs[51] = arg
			case n >= 60 && n <= 64:
				attrs[60] = arg
			case n == 73 || n == 74:
				attrs[73] = arg
			case n >= 1 && n <= 9 || n == 20 || n == 26 || n == 53:
				attrs[n] = arg
			}
		}
	}
	var b strings.Builder
	for _, arg := range attrs {
		if arg != "" {
			b.WriteString("\x1b[")
			b.WriteString(arg)
			b.WriteByte('m')
		}
	}
	return b.String()
}
