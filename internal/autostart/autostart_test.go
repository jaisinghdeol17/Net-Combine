package autostart

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskXMLSettings(t *testing.T) {
	x := taskXML(`C:\Program Files\NetCombine\NetCombine.exe`, "S-1-5-21-1-2-3-1001", "HighestAvailable")
	for _, want := range []string{
		"<RunLevel>HighestAvailable</RunLevel>",
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<Arguments>--tray</Arguments>",
		`<Command>"C:\Program Files\NetCombine\NetCombine.exe"</Command>`,
		"<WorkingDirectory>C:\\Program Files\\NetCombine</WorkingDirectory>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("task XML is missing %s", want)
		}
	}
	if x := taskXML(`C:\A&B\<x>.exe`, "S-1", "LeastPrivilege"); strings.Contains(x, "A&B") || strings.Contains(x, "<x>") {
		t.Error("path was not XML-escaped")
	}
}

// TestRegisterTaskWithWindows registers the real task definition (at normal privilege,
// which needs no admin rights) under a temporary name, checks it exists, then removes it.
func TestRegisterTaskWithWindows(t *testing.T) {
	name := fmt.Sprintf("NetCombine-test-%d", os.Getpid())
	exe := filepath.Join(t.TempDir(), "Net Combine & Co", "NetCombine.exe")
	t.Cleanup(func() { _ = remove(name) })

	if err := register(name, exe, "LeastPrivilege"); err != nil {
		t.Fatalf("Windows rejected the task definition: %v", err)
	}
	if !exists(name) {
		t.Fatal("task not found after registering")
	}
	out, err := run("/Query", "/TN", name, "/XML")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--tray", "PT10S", "<DisallowStartIfOnBatteries>false", "<ExecutionTimeLimit>PT0S"} {
		if !strings.Contains(out, want) {
			t.Errorf("registered task is missing %q", want)
		}
	}
	if err := register(name, exe, "LeastPrivilege"); err != nil {
		t.Fatalf("re-registering (update) failed: %v", err)
	}
	if err := remove(name); err != nil {
		t.Fatal(err)
	}
	if exists(name) {
		t.Fatal("task still present after removing")
	}
	if err := remove(name); err != nil {
		t.Fatalf("removing a missing task should succeed: %v", err)
	}
}
