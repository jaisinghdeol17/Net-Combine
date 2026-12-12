// Package autostart starts NetCombine in the tray when the user signs in to Windows.
//
// NetCombine needs Administrator rights, and the Startup folder or the registry Run key
// can't start an elevated app without a UAC prompt at every sign-in. A Task Scheduler
// task with "run with highest privileges" can, so that is what is registered.
package autostart

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// TaskName is the Task Scheduler task NetCombine registers.
const TaskName = "NetCombine"

// TrayArg is the command-line flag the task passes so NetCombine starts in the tray.
const TrayArg = "--tray"

func schtasks() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, "schtasks.exe")
}

func run(args ...string) (string, error) {
	cmd := exec.Command(schtasks(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Enabled reports whether the sign-in task exists.
func Enabled() bool { return exists(TaskName) }

func exists(name string) bool {
	_, err := run("/Query", "/TN", name)
	return err == nil
}

// Enable registers (or updates) the sign-in task to start exePath in the tray.
func Enable(exePath string) error { return register(TaskName, exePath, "HighestAvailable") }

func register(name, exePath, runLevel string) error {
	sid, err := currentUserSID()
	if err != nil {
		return fmt.Errorf("find current user: %w", err)
	}
	xmlPath := filepath.Join(os.TempDir(), "NetCombine-autostart.xml")
	if err := os.WriteFile(xmlPath, utf16File(taskXML(exePath, sid, runLevel)), 0o600); err != nil {
		return err
	}
	defer os.Remove(xmlPath)
	if out, err := run("/Create", "/TN", name, "/XML", xmlPath, "/F"); err != nil {
		return fmt.Errorf("create sign-in task: %v %s", err, out)
	}
	return nil
}

// Disable removes the sign-in task. Removing a task that doesn't exist is not an error.
func Disable() error { return remove(TaskName) }

func remove(name string) error {
	if !exists(name) {
		return nil
	}
	if out, err := run("/Delete", "/TN", name, "/F"); err != nil {
		return fmt.Errorf("remove sign-in task: %v %s", err, out)
	}
	return nil
}

func currentUserSID() (string, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// taskXML returns the Task Scheduler definition: start exePath --tray 10 seconds after
// the user signs in (elevated when runLevel is HighestAvailable), also on battery power,
// with no run-time limit.
func taskXML(exePath, userSID, runLevel string) string {
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Author>NetCombine</Author>
    <Description>Starts NetCombine in the system tray when you sign in. Turn off with "Start with Windows" in NetCombine's tray menu.</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>` + xmlEscape(userSID) + `</UserId>
      <Delay>PT10S</Delay>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + xmlEscape(userSID) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>` + runLevel + `</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>"` + xmlEscape(exePath) + `"</Command>
      <Arguments>` + TrayArg + `</Arguments>
      <WorkingDirectory>` + xmlEscape(filepath.Dir(exePath)) + `</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`
}

// utf16File encodes s as UTF-16LE with a byte-order mark, as schtasks /XML expects.
func utf16File(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2+2*len(u))
	b[0], b[1] = 0xFF, 0xFE
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2+2*i:], c)
	}
	return b
}
