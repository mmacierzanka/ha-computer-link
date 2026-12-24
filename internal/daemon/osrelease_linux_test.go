package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseOSName(t *testing.T) {
	for release, want := range map[string]string{
		"PRETTY_NAME=\"Debian GNU/Linux 13\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=13\n": "Debian GNU/Linux",
		"NAME=Fedora":                      "Fedora",
		"NAME='Some \\$ OS'\r\n":           "Some \\$ OS",
		`NAME="A \"quoted\" \\ \$name"`:    `A "quoted" \ $name`,
		"NAME=\"Tab\tand\x1b[31m\u0085\"":  "Taband[31m",
		"NAME=" + strings.Repeat("ż", 101): strings.Repeat("ż", 100),
		"":                                 "Linux",
		"NAME=\n":                          "Linux",
		"NAME=\"  \"":                      "Linux",
		"NAME=\"":                          `"`,
		"# NAME=Comment\nBUILD_NAME=x\n":   "Linux",
	} {
		if got := parseOSName(release); got != want {
			t.Errorf("%q: got %q, want %q", release, got, want)
		}
	}
}

func TestOSNameFallback(t *testing.T) {
	defer func(paths []string) { osReleasePaths = paths }(osReleasePaths)
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	osReleasePaths = []string{first, second}
	if got := osName(); got != "Linux" {
		t.Errorf("no file: %q", got)
	}
	os.WriteFile(second, []byte("NAME=Second"), 0o600)
	if got := osName(); got != "Second" {
		t.Errorf("only the second file: %q", got)
	}
	os.WriteFile(first, []byte("ID=first"), 0o600)
	if got := osName(); got != "Linux" {
		t.Errorf("a first file without a name: %q", got)
	}
}
