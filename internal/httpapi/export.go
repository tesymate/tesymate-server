package httpapi

import (
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tesymate/tesymate-server/internal/api"
	"github.com/tesymate/tesymate-server/internal/store"
)

// csvOut writes CSV with a UTF-8 byte order mark, so spreadsheet apps read non-ASCII place names
// correctly. With ';' as separator numbers use a decimal comma.
type csvOut struct {
	w     *csv.Writer
	comma bool
	loc   *time.Location
}

func newCSV(w http.ResponseWriter, name, sep string, loc *time.Location) *csvOut {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	if sep == ";" {
		cw.Comma = ';'
	}
	return &csvOut{w: cw, comma: sep == ";", loc: loc}
}

func (c *csvOut) num(v *float64, digits int) string {
	if v == nil {
		return ""
	}
	s := strconv.FormatFloat(*v, 'f', digits, 64)
	if c.comma {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

func (c *csvOut) int(v *int) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(*v)
}

func (c *csvOut) time(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.In(c.loc).Format("2006-01-02 15:04")
}

func label(p *api.Place) string {
	if p == nil || p.Label == nil {
		return ""
	}
	return *p.Label
}

func str(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (s *Server) exportArgs(w http.ResponseWriter, r *http.Request, carID int32, from, to *time.Time, tz *string) (store.Range, *time.Location, bool) {
	rng, err := store.OpenRange(from, to)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return rng, nil, false
	}
	name := "UTC"
	if tz != nil && *tz != "" {
		name = *tz
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "unknown time zone: "+name)
		return rng, nil, false
	}
	return rng, loc, s.carExists(w, r, carID)
}

func (s *Server) ExportDrives(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.ExportDrivesParams) {
	rng, loc, ok := s.exportArgs(w, r, carID, p.From, p.To, p.Tz)
	if !ok {
		return
	}
	drives, err := s.Store.ExportDrives(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sep := ","
	if p.Sep != nil {
		sep = string(*p.Sep)
	}
	c := newCSV(w, "tesymate-drives.csv", sep, loc)
	_ = c.w.Write([]string{"id", "start", "end", "from", "to", "distance_km", "duration_min", "energy_kwh",
		"efficiency_wh_per_km", "start_battery_pct", "end_battery_pct", "odometer_start_km", "odometer_end_km",
		"max_speed_kmh", "max_power_kw", "outside_temp_c", "ascent_m", "descent_m"})
	for _, d := range drives {
		_ = c.w.Write([]string{strconv.FormatInt(d.Id, 10), c.time(&d.StartDate), c.time(d.EndDate),
			label(d.Start), label(d.End), c.num(d.DistanceKm, 2), c.int(d.DurationMin), c.num(d.EnergyUsedKwh, 2),
			c.num(d.EfficiencyWhPerKm, 0), c.int(d.StartBatteryLevel), c.int(d.EndBatteryLevel),
			c.num(d.StartKm, 1), c.num(d.EndKm, 1), c.int(d.SpeedMaxKmh), c.int(d.PowerMaxKw),
			c.num(d.OutsideTempAvgC, 1), c.int(d.AscentM), c.int(d.DescentM)})
	}
	c.w.Flush()
}

func (s *Server) ExportCharges(w http.ResponseWriter, r *http.Request, carID api.CarId, p api.ExportChargesParams) {
	rng, loc, ok := s.exportArgs(w, r, carID, p.From, p.To, p.Tz)
	if !ok {
		return
	}
	charges, err := s.Store.ExportCharges(r.Context(), carID, rng)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sep := ","
	if p.Sep != nil {
		sep = string(*p.Sep)
	}
	c := newCSV(w, "tesymate-charges.csv", sep, loc)
	_ = c.w.Write([]string{"id", "start", "end", "place", "type", "charger_brand", "energy_added_kwh",
		"energy_used_kwh", "cost", "start_battery_pct", "end_battery_pct", "duration_min", "max_power_kw",
		"outside_temp_c", "latitude", "longitude"})
	for _, ch := range charges {
		typ := "AC"
		if ch.FastCharger != nil && *ch.FastCharger {
			typ = "DC"
		}
		var lat, lng *float64
		if ch.Location != nil {
			lat, lng = &ch.Location.Latitude, &ch.Location.Longitude
		}
		_ = c.w.Write([]string{strconv.FormatInt(ch.Id, 10), c.time(&ch.StartDate), c.time(ch.EndDate),
			label(ch.Place), typ, str(ch.Brand), c.num(ch.EnergyAddedKwh, 2), c.num(ch.EnergyUsedKwh, 2),
			c.num(ch.Cost, 2), c.int(ch.StartBatteryLevel), c.int(ch.EndBatteryLevel), c.int(ch.DurationMin),
			c.int(ch.MaxPowerKw), c.num(ch.OutsideTempAvgC, 1), c.num(lat, 6), c.num(lng, 6)})
	}
	c.w.Flush()
}

func (s *Server) ExportDriveGpx(w http.ResponseWriter, r *http.Request, carID api.CarId, driveID int64) {
	start, pts, err := s.Store.DriveTrack(r.Context(), carID, driveID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/gpx+xml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tesymate-drive-%d.gpx"`, driveID))
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<gpx version="1.1" creator="Tesymate" xmlns="http://www.topografix.com/GPX/1/1">` + "\n")
	fmt.Fprintf(&b, "<metadata><time>%s</time></metadata>\n<trk><name>", start.Format(time.RFC3339))
	_ = xml.EscapeText(&b, []byte(fmt.Sprintf("Drive %d, %s", driveID, start.Format("2006-01-02 15:04 UTC"))))
	b.WriteString("</name><trkseg>\n")
	for _, p := range pts {
		fmt.Fprintf(&b, `<trkpt lat="%.6f" lon="%.6f">`, p.Lat, p.Lng)
		if p.Elevation != nil {
			fmt.Fprintf(&b, "<ele>%.1f</ele>", *p.Elevation)
		}
		fmt.Fprintf(&b, "<time>%s</time></trkpt>\n", p.Time.Format(time.RFC3339))
	}
	b.WriteString("</trkseg></trk>\n</gpx>\n")
	_, _ = w.Write([]byte(b.String()))
}
