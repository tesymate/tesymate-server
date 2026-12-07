package store

import (
	"testing"
	"time"
)

func TestSoftwareHistory(t *testing.T) {
	v := func(s string) *string { return &s }
	d := func(day, h, m int) time.Time { return time.Date(2026, 1, day, h, m, 0, 0, time.UTC) }
	e := func(t time.Time) *time.Time { return &t }
	rows := []updateRow{
		{start: d(1, 10, 0), end: e(d(1, 10, 0)), version: v("2025.44.1")}, // first seen
		{start: d(11, 3, 0), end: e(d(11, 3, 40)), version: v("2026.2.1")},
		{start: d(21, 3, 0), end: e(d(21, 3, 20)), version: v("2026.2.3")},
	}
	h := softwareHistory(rows, d(31, 3, 20))

	if *h.CurrentVersion != "2026.2.3" || h.UpdateCount != 2 || len(h.Updates) != 3 {
		t.Fatalf("history = %+v", h)
	}
	if h.Updates[0].Version != "2026.2.3" || !h.Updates[2].FirstSeen || h.Updates[2].InstallMinutes != nil {
		t.Fatalf("order or first seen wrong: %+v", h.Updates)
	}
	if *h.Updates[0].DaysOnVersion != 10 || *h.Updates[1].InstallMinutes != 40 {
		t.Fatalf("days %v, minutes %v", *h.Updates[0].DaysOnVersion, *h.Updates[1].InstallMinutes)
	}
	if *h.AvgDaysBetween != 10 || *h.AvgInstallMinutes != 30 {
		t.Fatalf("avg days %v, avg minutes %v", *h.AvgDaysBetween, *h.AvgInstallMinutes)
	}
}
