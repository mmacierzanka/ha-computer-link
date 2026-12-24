package daemon

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"unicode"
)

const maxOSName = 100

var osReleasePaths = []string{"/etc/os-release", "/usr/lib/os-release"}

// osName returns the name of the operating system without its version.
func osName() string {
	for _, path := range osReleasePaths {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return parseOSName(string(data))
	}
	return parseOSName("")
}

func parseOSName(release string) string {
	name := ""
	for line := range strings.Lines(release) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "NAME="); ok {
			name = unquote(value)
		}
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	runes := []rune(strings.TrimSpace(name))
	if len(runes) == 0 {
		return "Linux"
	}
	return string(runes[:min(len(runes), maxOSName)])
}

// unquote reads a value the way a shell does, see os-release(5).
func unquote(value string) string {
	if len(value) >= 2 && value[0] == value[len(value)-1] {
		switch value[0] {
		case '\'':
			return value[1 : len(value)-1]
		case '"':
			value = value[1 : len(value)-1]
		}
	}
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, `$`, "\\`", "`").Replace(value)
}
