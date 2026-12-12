package netwin

import (
	"fmt"
	"testing"
	"time"
)

func TestSingleInstanceSignalsExisting(t *testing.T) {
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mutexName := `Local\NetCombine_Test_Mutex_` + suffix
	eventName := `Local\NetCombine_Test_Event_` + suffix

	inst1, primary1, err := AcquireNamedSingleInstance(mutexName, eventName)
	if err != nil {
		t.Fatalf("first AcquireNamedSingleInstance failed: %v", err)
	}
	if !primary1 || inst1 == nil {
		t.Fatalf("expected first instance to be primary")
	}
	defer inst1.Release()

	woken := make(chan struct{}, 2)
	inst1.WatchWake(func() {
		select {
		case woken <- struct{}{}:
		default:
		}
	})

	inst2, primary2, err := AcquireNamedSingleInstance(mutexName, eventName)
	if err != nil {
		t.Fatalf("second AcquireNamedSingleInstance failed: %v", err)
	}
	if primary2 || inst2 != nil {
		if inst2 != nil {
			inst2.Release()
		}
		t.Fatalf("expected second instance not to be primary")
	}

	select {
	case <-woken:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first instance to receive wake signal")
	}

	// Releasing first instance allows a subsequent launch to acquire ownership.
	inst1.Release()
	inst3, primary3, err := AcquireNamedSingleInstance(mutexName, eventName)
	if err != nil {
		t.Fatalf("third AcquireNamedSingleInstance after release failed: %v", err)
	}
	if !primary3 || inst3 == nil {
		t.Fatalf("expected third instance to become primary after release")
	}
	inst3.Release()
}
