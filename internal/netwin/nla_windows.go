package netwin

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	networkListProfilesKey   = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Profiles`
	networkListUnmanagedKey  = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Signatures\Unmanaged`
	networkListManagedKey    = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Signatures\Managed`
)

// legacyProfileName is what older profiles were renamed to so the live one could be
// "NetCombine"; they are leftovers and are removed like numbered duplicates.
const legacyProfileName = "NetCombine Legacy"

// isNetCombineProfileName reports whether name matches "NetCombine", an
// auto-numbered Windows NLA suffix such as "NetCombine 2" .. "NetCombine 99",
// or a "NetCombine Legacy" leftover.
func isNetCombineProfileName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if strings.EqualFold(trimmed, TunnelAdapterName) || strings.EqualFold(trimmed, legacyProfileName) {
		return true
	}
	prefix := strings.ToLower(TunnelAdapterName) + " "
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, prefix) {
		return false
	}
	rest := strings.TrimSpace(lower[len(prefix):])
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

// isNumberedNetCombineName reports whether name is a duplicate to remove: a numbered NLA
// profile like "NetCombine 9", or a "NetCombine Legacy" leftover.
func isNumberedNetCombineName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return isNetCombineProfileName(trimmed) && !strings.EqualFold(trimmed, TunnelAdapterName)
}

// CleanupStaleTunnelNLAProfiles removes old auto-numbered or orphaned NetCombine
// NLA profiles from the Windows NetworkList registry so the persistent virtual
// adapter is always named "NetCombine" without "NetCombine 2..N" suffixes.
func CleanupStaleTunnelNLAProfiles() {
	cleanupTunnelNLAProfiles(true)
}

// CleanupNumberedTunnelNLAProfiles deletes only numbered duplicate profiles
// such as "NetCombine 2" .. "NetCombine 99" while preserving "NetCombine".
func CleanupNumberedTunnelNLAProfiles() {
	cleanupTunnelNLAProfiles(false)
}

func cleanupTunnelNLAProfiles(includeExact bool) {
	deletedGUIDs := make(map[string]bool)

	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, networkListProfilesKey, registry.ENUMERATE_SUB_KEYS); err == nil {
		names, _ := k.ReadSubKeyNames(-1)
		_ = k.Close()
		for _, sub := range names {
			subPath := networkListProfilesKey + `\` + sub
			sk, serr := registry.OpenKey(registry.LOCAL_MACHINE, subPath, registry.QUERY_VALUE)
			if serr != nil {
				continue
			}
			profName, _, _ := sk.GetStringValue("ProfileName")
			desc, _, _ := sk.GetStringValue("Description")
			_ = sk.Close()

			shouldDelete := isNumberedNetCombineName(profName)
			if includeExact && (isNetCombineProfileName(profName) || strings.EqualFold(strings.TrimSpace(desc), TunnelAdapterName)) {
				shouldDelete = true
			}
			if shouldDelete {
				if derr := registry.DeleteKey(registry.LOCAL_MACHINE, subPath); derr == nil {
					deletedGUIDs[strings.ToUpper(strings.TrimSpace(sub))] = true
				}
			}
		}
	}

	cleanupSignatureKeys := func(baseKey string) {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, baseKey, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			return
		}
		names, _ := k.ReadSubKeyNames(-1)
		_ = k.Close()
		for _, sub := range names {
			subPath := baseKey + `\` + sub
			sk, serr := registry.OpenKey(registry.LOCAL_MACHINE, subPath, registry.QUERY_VALUE)
			if serr != nil {
				continue
			}
			profGUID, _, _ := sk.GetStringValue("ProfileGuid")
			desc, _, _ := sk.GetStringValue("Description")
			_ = sk.Close()

			shouldDelete := deletedGUIDs[strings.ToUpper(strings.TrimSpace(profGUID))]
			if includeExact && strings.EqualFold(strings.TrimSpace(desc), TunnelAdapterName) {
				shouldDelete = true
			}
			if shouldDelete {
				_ = registry.DeleteKey(registry.LOCAL_MACHINE, subPath)
			}
		}
	}

	cleanupSignatureKeys(networkListUnmanagedKey)
	cleanupSignatureKeys(networkListManagedKey)
}

// InterfaceGUIDByIndex resolves the Windows interface GUID string ({...}) for ifIndex.
func InterfaceGUIDByIndex(ifIndex uint32) (string, error) {
	if ifIndex == 0 {
		return "", fmt.Errorf("invalid interface index 0")
	}
	iphlpapi := windows.NewLazySystemDLL("iphlpapi.dll")
	procIdxToLuid := iphlpapi.NewProc("ConvertInterfaceIndexToLuid")
	procLuidToGuid := iphlpapi.NewProc("ConvertInterfaceLuidToGuid")
	if err := procIdxToLuid.Find(); err != nil {
		return "", err
	}
	if err := procLuidToGuid.Find(); err != nil {
		return "", err
	}
	var luid uint64
	r1, _, _ := procIdxToLuid.Call(uintptr(ifIndex), uintptr(unsafe.Pointer(&luid)))
	if r1 != 0 {
		return "", windows.Errno(r1)
	}
	var guid windows.GUID
	r2, _, _ := procLuidToGuid.Call(uintptr(unsafe.Pointer(&luid)), uintptr(unsafe.Pointer(&guid)))
	if r2 != 0 {
		return "", windows.Errno(r2)
	}
	return guid.String(), nil
}

// EnsureTunnelNetworkProfileName guarantees that Windows NLM names the connected
// virtual adapter profile literally "NetCombine" (with no numeric suffix).
func EnsureTunnelNetworkProfileName(ifIndex uint32, desiredName string) {
	if desiredName == "" {
		desiredName = TunnelAdapterName
	}
	guidStr, err := InterfaceGUIDByIndex(ifIndex)
	if err != nil || guidStr == "" {
		guidStr = TunnelAdapterGUID.String()
	}
	esc := func(s string) string {
		return strings.ReplaceAll(s, `'`, `''`)
	}
	// Run via Windows Network List Manager COM (INetworkListManager) so both
	// netprofm's live cache and the taskbar network flyout reflect "NetCombine".
	ps := fmt.Sprintf(
		`$target = ('%s').Trim('{}').ToLowerInvariant(); `+
			`$want = '%s'; `+
			`$nlm = [Activator]::CreateInstance([Type]::GetTypeFromCLSID([Guid]'{DCB00C01-570F-4A9B-8D69-199FDBA5723B}')); `+
			`$targetNetId = $null; `+
			`foreach ($c in $nlm.GetNetworkConnections()) { `+
			`  try { `+
			`    if ($c.GetAdapterId().ToString().Trim('{}').ToLowerInvariant() -eq $target) { `+
			`      $n = $c.GetNetwork(); `+
			`      $targetNetId = $n.GetNetworkId().ToString(); `+
			`      if ($n.GetName() -ne $want) { $n.SetName($want) }; `+
			`    } `+
			`  } catch {} `+
			`}; `+
			`foreach ($n in $nlm.GetNetworks(2)) { `+
			`  try { `+
			`    $nm = $n.GetName(); `+
			`    $id = $n.GetNetworkId().ToString(); `+
			`    if ($id -ne $targetNetId -and ($nm -eq $want -or $nm -match '^NetCombine\s+\d+$')) { `+
			`      $n.SetName('NetCombine Legacy') `+
			`    } `+
			`  } catch {} `+
			`}; `+
			`if ($targetNetId) { `+
			`  foreach ($n in $nlm.GetNetworks(1)) { `+
			`    try { `+
			`      if ($n.GetNetworkId().ToString() -eq $targetNetId -and $n.GetName() -ne $want) { $n.SetName($want) } `+
			`    } catch {} `+
			`  } `+
			`}`,
		esc(guidStr), esc(desiredName),
	)
	cmd := exec.Command(PowerShellPath(), "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	_ = cmd.Run()
}

// EnsureTunnelNetworkProfileNameAsync ensures the connected NLA profile name settles
// to "NetCombine" after NLA finishes identifying the tunnel interface.
func EnsureTunnelNetworkProfileNameAsync(ctx context.Context, ifIndex uint32, desiredName string) {
	go func() {
		for _, d := range []time.Duration{150 * time.Millisecond, 600 * time.Millisecond, 1500 * time.Millisecond} {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
			CleanupNumberedTunnelNLAProfiles()
			EnsureTunnelNetworkProfileName(ifIndex, desiredName)
		}
	}()
}
