package netwin

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	DefaultInstanceMutexName = `Local\NetCombine_SingleInstance_v1`
	DefaultWakeEventName     = `Local\NetCombine_WakeWindow_v1`
	eventModifyState         = 0x0002
)

// SingleInstance guards against duplicate GUI instances and wakes an existing
// instance (even when hidden in the system tray) upon a second launch.
type SingleInstance struct {
	mu        sync.Mutex
	mutexH    windows.Handle
	wakeH     windows.Handle
	stopH     windows.Handle
	closed    bool
	watchOnce sync.Once
}

// AcquireSingleInstance tries to claim the primary NetCombine GUI lock.
// If another instance is already running, it signals that instance to restore
// its window and returns (nil, false, nil).
func AcquireSingleInstance() (*SingleInstance, bool, error) {
	return AcquireNamedSingleInstance(DefaultInstanceMutexName, DefaultWakeEventName)
}

// AcquireNamedSingleInstance is the testable parameterized implementation of AcquireSingleInstance.
func AcquireNamedSingleInstance(mutexName, wakeEventName string) (*SingleInstance, bool, error) {
	sa := permissiveSessionSecurityAttributes()

	mNamePtr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return nil, false, err
	}
	mh, err := windows.CreateMutex(sa, false, mNamePtr)
	if mh == 0 {
		return nil, false, fmt.Errorf("CreateMutex: %w", err)
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(mh)
		_ = signalNamedWakeEvent(wakeEventName)
		return nil, false, nil
	}

	eNamePtr, err := windows.UTF16PtrFromString(wakeEventName)
	if err != nil {
		_ = windows.CloseHandle(mh)
		return nil, false, err
	}
	wh, err := windows.CreateEvent(sa, 0, 0, eNamePtr)
	if wh == 0 {
		_ = windows.CloseHandle(mh)
		return nil, false, fmt.Errorf("CreateEvent(wake): %w", err)
	}

	sh, err := windows.CreateEvent(nil, 1, 0, nil)
	if sh == 0 {
		_ = windows.CloseHandle(wh)
		_ = windows.CloseHandle(mh)
		return nil, false, fmt.Errorf("CreateEvent(stop): %w", err)
	}

	return &SingleInstance{
		mutexH: mh,
		wakeH:  wh,
		stopH:  sh,
	}, true, nil
}

// WatchWake invokes onWake whenever another NetCombine launch signals this instance.
func (s *SingleInstance) WatchWake(onWake func()) {
	if s == nil || onWake == nil {
		return
	}
	s.watchOnce.Do(func() {
		go func() {
			handles := [2]windows.Handle{s.wakeH, s.stopH}
			for {
				s.mu.Lock()
				closed := s.closed
				s.mu.Unlock()
				if closed {
					return
				}
				res, err := windows.WaitForMultipleObjects(handles[:], false, windows.INFINITE)
				if err != nil {
					return
				}
				switch res {
				case windows.WAIT_OBJECT_0:
					onWake()
				case windows.WAIT_OBJECT_0 + 1:
					return
				default:
					return
				}
			}
		}()
	})
}

// Release releases the single-instance handles and stops WatchWake.
func (s *SingleInstance) Release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	sh := s.stopH
	wh := s.wakeH
	mh := s.mutexH
	s.stopH = 0
	s.wakeH = 0
	s.mutexH = 0
	s.mu.Unlock()

	if sh != 0 {
		_ = windows.SetEvent(sh)
		_ = windows.CloseHandle(sh)
	}
	if wh != 0 {
		_ = windows.CloseHandle(wh)
	}
	if mh != 0 {
		_ = windows.CloseHandle(mh)
	}
}

func signalNamedWakeEvent(wakeEventName string) error {
	// Allow the existing background process to bring its window to the foreground.
	allowSetForegroundAny()

	eNamePtr, err := windows.UTF16PtrFromString(wakeEventName)
	if err != nil {
		return err
	}
	h, err := windows.OpenEvent(eventModifyState, false, eNamePtr)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.SetEvent(h)
}

func allowSetForegroundAny() {
	user32 := windows.NewLazySystemDLL("user32.dll")
	proc := user32.NewProc("AllowSetForegroundWindow")
	if proc.Find() == nil {
		const asfwAny = ^uintptr(0)
		_, _, _ = proc.Call(asfwAny)
	}
}

func permissiveSessionSecurityAttributes() *windows.SecurityAttributes {
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;AU)")
	if err != nil || sd == nil {
		return nil
	}
	return &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
}
