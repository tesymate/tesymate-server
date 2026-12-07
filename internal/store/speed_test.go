package store

import "testing"

func TestSpeedBandList(t *testing.T) {
	sec := make([]int64, speedBands)
	sec[0], sec[1], sec[3] = 1800, 3600, 1800 // 0–10, 10–20, 30–40; 20–30 empty but kept
	bands, hours := speedBandList(sec)
	if hours != 2 || len(bands) != 4 {
		t.Fatalf("hours %v, bands %d", hours, len(bands))
	}
	if bands[1].Percent != 50 || *bands[3].To != 40 || bands[2].Hours != 0 {
		t.Fatalf("bands = %+v", bands)
	}

	sec = make([]int64, speedBands)
	sec[speedBands-1] = 60
	bands, _ = speedBandList(sec)
	if last := bands[len(bands)-1]; last.To != nil || last.From != 130 {
		t.Fatalf("open band = %+v", last)
	}
	if b, h := speedBandList(make([]int64, speedBands)); len(b) != 0 || h != 0 {
		t.Fatal("empty input")
	}
}
