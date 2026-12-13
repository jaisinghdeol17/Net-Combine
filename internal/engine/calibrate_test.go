package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"netcombine/internal/model"
)

func TestCalibrateWithRetryRemeasuresOnlyMissedLinks(t *testing.T) {
	eth := model.AdapterInfo{IfIndex: 14, Name: "Ethernet"}
	phone := model.AdapterInfo{IfIndex: 19, Name: "Ethernet 2"}

	var calls [][]uint32
	measure := func(_ context.Context, list []model.AdapterInfo) map[uint32]float64 {
		var idx []uint32
		for _, a := range list {
			idx = append(idx, a.IfIndex)
		}
		calls = append(calls, idx)
		if len(calls) == 1 {
			return map[uint32]float64{14: 290} // the phone link is in a dead stretch
		}
		return map[uint32]float64{19: 63}
	}
	got := map[uint32]float64{}
	var misses []bool
	calibrateWithRetry(context.Background(), []model.AdapterInfo{eth, phone}, 3, time.Millisecond, measure,
		func(l []model.AdapterInfo) []model.AdapterInfo { return l },
		func(a model.AdapterInfo, mbps float64) { got[a.IfIndex] = mbps },
		func(_ model.AdapterInfo, willRetry bool) { misses = append(misses, willRetry) },
	)

	if want := [][]uint32{{14, 19}, {19}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("measure calls = %v, want %v", calls, want)
	}
	if got[14] != 290 || got[19] != 63 {
		t.Fatalf("results = %v", got)
	}
	if !reflect.DeepEqual(misses, []bool{true}) {
		t.Fatalf("misses = %v, want one retryable miss", misses)
	}
}

func TestCalibrateWithRetryGivesUpAfterAttempts(t *testing.T) {
	phone := model.AdapterInfo{IfIndex: 19}
	n := 0
	var misses []bool
	calibrateWithRetry(context.Background(), []model.AdapterInfo{phone}, 3, time.Millisecond,
		func(context.Context, []model.AdapterInfo) map[uint32]float64 { n++; return nil },
		func(l []model.AdapterInfo) []model.AdapterInfo { return l },
		func(model.AdapterInfo, float64) { t.Fatal("unexpected result") },
		func(_ model.AdapterInfo, willRetry bool) { misses = append(misses, willRetry) },
	)
	if n != 3 {
		t.Fatalf("measured %d times, want 3", n)
	}
	if !reflect.DeepEqual(misses, []bool{true, true, false}) {
		t.Fatalf("misses = %v", misses)
	}
}

func TestCalibrateWithRetryStopsWhenFilterDropsLinks(t *testing.T) {
	n := 0
	calibrateWithRetry(context.Background(), []model.AdapterInfo{{IfIndex: 19}}, 3, time.Millisecond,
		func(context.Context, []model.AdapterInfo) map[uint32]float64 { n++; return nil },
		func([]model.AdapterInfo) []model.AdapterInfo { return nil }, // e.g. combining stopped
		func(model.AdapterInfo, float64) {},
		func(model.AdapterInfo, bool) {},
	)
	if n != 1 {
		t.Fatalf("measured %d times, want 1", n)
	}
}
