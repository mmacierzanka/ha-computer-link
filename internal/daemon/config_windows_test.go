package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// giveAway makes path belong to another user, which only an administrator can do.
func giveAway(t *testing.T, path, owner string) {
	t.Helper()
	enableRestorePrivilege(t)
	sid, err := windows.StringToSid(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, sid, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// enableRestorePrivilege lets this process create objects of any owner.
func enableRestorePrivilege(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an administrator")
	}
	if err := enablePrivilege("SeRestorePrivilege"); err != nil {
		t.Fatal(err)
	}
}

func normalized(t *testing.T, access string) string {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.String()
}

func TestStateDirIsProtected(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an administrator")
	}
	created := filepath.Join(t.TempDir(), "created")
	existing := filepath.Join(t.TempDir(), "existing")
	os.Mkdir(existing, 0o700)
	file := filepath.Join(existing, "config.json")
	os.WriteFile(file, []byte("{}"), 0o600)
	// An administrator's own files may belong to the user instead of the group.
	giveAway(t, existing, administratorsSID)
	giveAway(t, file, superuser)
	for _, dir := range []string{created, existing} {
		for range 2 {
			if err := prepareStateDir(dir, false); err != nil {
				t.Fatal(err)
			}
		}
		// Windows adds that inheriting has been worked out.
		if got := strings.Replace(accessTo(t, dir), "D:PAI", "D:P", 1); got != normalized(t, stateDirAccess) {
			t.Errorf("%s: %s", filepath.Base(dir), got)
		}
	}
	if got := strings.Replace(accessTo(t, file), "D:PAI", "D:P", 1); got != normalized(t, stateFileAccess) {
		t.Errorf("config.json: %s", got)
	}
}

func TestForeignStateIsRefused(t *testing.T) {
	const other = "S-1-5-32-545" // the group Users stands for anyone who isn't trusted
	for _, custom := range []bool{false, true} {
		for _, foreign := range []string{"", "config.json"} {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600)
			giveAway(t, dir, administratorsSID)
			giveAway(t, filepath.Join(dir, "config.json"), administratorsSID)
			if err := prepareStateDir(dir, custom); err != nil {
				t.Errorf("custom %t: %v", custom, err)
			}
			giveAway(t, filepath.Join(dir, foreign), other)
			if err := prepareStateDir(dir, custom); err == nil || !strings.Contains(err.Error(), other) {
				t.Errorf("custom %t, foreign %q: %v", custom, foreign, err)
			}
		}
	}
}

func TestCustomStateDirKeepsPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := prepareStateDir(dir, true); err != nil {
		t.Fatal(err)
	}
	before := accessTo(t, dir)
	if err := (config{}).save(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	if err := prepareStateDir(dir, true); err != nil || accessTo(t, dir) != before {
		t.Errorf("%v, permissions %s, before %s", err, accessTo(t, dir), before)
	}
}

func TestOwnUserOnlyInCustomStateDir(t *testing.T) {
	dir := t.TempDir()
	enableRestorePrivilege(t)
	giveAway(t, dir, ownUser())
	if err := prepareStateDir(dir, true); err != nil {
		t.Errorf("custom: %v", err)
	}
	if err := prepareStateDir(dir, false); err == nil {
		t.Error("accepted as the usual directory")
	}
}

func TestPlantedTemporaryFileIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	planted, err := os.Create(path + ".tmp")
	if err != nil {
		t.Fatal(err)
	}
	planted.Close()
	if err := (config{}).save(path); err != nil {
		t.Fatal(err)
	}
	checkPrivate(t, path)
}

func TestForeignSystemsFileIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), systemsFileName)
	if err := saveFile(path, systemsFile{choices{windowsID: linuxID}}); err != nil {
		t.Fatal(err)
	}
	checkPrivate(t, path)
	if got := loadChoices(path); len(got) != 1 {
		t.Errorf("own: %v", got)
	}
	giveAway(t, path, "S-1-5-32-545")
	if got := loadChoices(path); len(got) != 0 {
		t.Errorf("foreign: %v", got)
	}
}

func TestForeignSettingsFileIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), settingsFileName)
	want := extraSettings{RestartDelaySeconds: 30, RestartIntoDelaySeconds: 45, AllowNotifications: false}
	if err := saveFile(path, want); err != nil {
		t.Fatal(err)
	}
	checkPrivate(t, path)
	if got, exists := loadExtraSettings(path, defaultDelay); !exists || got != want {
		t.Errorf("own: %+v (exists=%t)", got, exists)
	}
	giveAway(t, path, "S-1-5-32-545")
	if got, exists := loadExtraSettings(path, defaultDelay); exists || got != defaultExtraSettings(defaultDelay) {
		t.Errorf("foreign: %+v (exists=%t)", got, exists)
	}
}
