//go:build !windows

package i18n

import "os"

func Detect() Lang {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if l, ok := Parse(os.Getenv(key)); ok {
			return l
		}
	}
	return EN
}
