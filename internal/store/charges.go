package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tesymate/tesymate-server/internal/api"
)

var chargeSelect = `
	SELECT cp.id, cp.start_date, cp.end_date, cp.duration_min,
	       ` + placeLabel("g", "a") + `, cp.geofence_id, cp.address_id,
	       p.latitude::float8, p.longitude::float8,
	       cp.start_battery_level, cp.end_battery_level,
	       cp.charge_energy_added::float8, cp.charge_energy_used::float8, cp.cost::float8,
	       cp.outside_temp_avg::float8, agg.fast, agg.max_power,
	       agg.brand, agg.type, agg.cable
	FROM public.charging_processes cp
	LEFT JOIN public.positions p  ON p.id = cp.position_id
	LEFT JOIN public.addresses a  ON a.id = cp.address_id
	LEFT JOIN public.geofences g  ON g.id = cp.geofence_id
	LEFT JOIN LATERAL (
		SELECT bool_or(c.fast_charger_present) AS fast, max(c.charger_power) AS max_power,
		       -- The car reports "<invalid>" for unknown values, and a brand (often "Tesla") even
		       -- on AC; the brand and type only describe a DC charger.
		       max(NULLIF(c.fast_charger_brand, '<invalid>')) FILTER (WHERE c.fast_charger_present) AS brand,
		       max(NULLIF(c.fast_charger_type, '<invalid>')) FILTER (WHERE c.fast_charger_present) AS type,
		       max(NULLIF(c.conn_charge_cable, '<invalid>')) AS cable
		FROM public.charges c WHERE c.charging_process_id = cp.id
	) agg ON true`

type chargeRow struct {
	api.Charge
	brand, typ, cable *string
}

func scanCharge(row pgx.CollectableRow) (chargeRow, error) {
	var r chargeRow
	c := &r.Charge
	var dur, sBat, eBat, maxPower *int16
	var geo, addr *int32
	var lat, lng *float64
	c.Place = &api.Place{}
	err := row.Scan(&c.Id, &c.StartDate, &c.EndDate, &dur,
		&c.Place.Label, &geo, &addr, &lat, &lng,
		&sBat, &eBat, &c.EnergyAddedKwh, &c.EnergyUsedKwh, &c.Cost,
		&c.OutsideTempAvgC, &c.FastCharger, &maxPower,
		&r.brand, &r.typ, &r.cable)
	c.DurationMin, c.StartBatteryLevel, c.EndBatteryLevel = intp(dur), intp(sBat), intp(eBat)
	c.MaxPowerKw = intp(maxPower)
	c.Place.GeofenceId, c.Place.AddressId = intp(geo), intp(addr)
	if lat != nil && lng != nil {
		c.Location = &api.Location{Latitude: *lat, Longitude: *lng}
	}
	return r, err
}

func (s *Store) Charges(ctx context.Context, carID int32, r Range, cur *Cursor, limit int, f TagFilter) (api.ChargePage, error) {
	ct, cid := keysetArgs(cur)
	tags, untagged := f.args()
	rows, err := s.db.Query(ctx, chargeSelect+`
		WHERE cp.car_id = $1 AND cp.end_date IS NOT NULL
		  AND cp.start_date >= $2 AND cp.start_date < $3
		  AND (cp.start_date, cp.id) < ($4, $5)
		  AND `+tagFilterSQL("'charge'", "cp.id", 7, 8)+`
		ORDER BY cp.start_date DESC, cp.id DESC
		LIMIT $6`, carID, r.From, r.To, ct, cid, limit+1, tags, untagged)
	if err != nil {
		return api.ChargePage{}, err
	}
	rs, err := pgx.CollectRows(rows, scanCharge)
	if err != nil {
		return api.ChargePage{}, err
	}
	page := api.ChargePage{Items: make([]api.Charge, 0, len(rs))}
	for _, r := range rs {
		page.Items = append(page.Items, r.Charge)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = ptr(Cursor{T: last.StartDate, ID: last.Id}.Encode())
	}
	return page, s.annotateCharges(ctx, page.Items)
}

func (s *Store) Charge(ctx context.Context, carID int32, chargeID int64) (api.ChargeDetail, error) {
	var out api.ChargeDetail
	rows, err := s.db.Query(ctx, chargeSelect+` WHERE cp.car_id = $1 AND cp.id = $2`, carID, chargeID)
	if err != nil {
		return out, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanCharge)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}

	srows, err := s.db.Query(ctx, `
		SELECT date, battery_level, charger_power, charger_voltage, charger_actual_current,
		       charger_phases, charge_energy_added::float8, outside_temp::float8
		FROM public.charges WHERE charging_process_id = $1 ORDER BY date`, chargeID)
	if err != nil {
		return out, err
	}
	samples, err := pgx.CollectRows(srows, func(row pgx.CollectableRow) (api.ChargeSample, error) {
		var c api.ChargeSample
		var bat, power, volt, cur, phases *int16
		err := row.Scan(&c.T, &bat, &power, &volt, &cur, &phases, &c.EnergyAddedKwh, &c.OutsideTempC)
		c.BatteryLevel, c.PowerKw, c.VoltageV, c.CurrentA, c.Phases = intp(bat), intp(power), intp(volt), intp(cur), intp(phases)
		return c, err
	})
	if err != nil {
		return out, err
	}

	cs := []api.Charge{r.Charge}
	if err := s.annotateCharges(ctx, cs); err != nil {
		return out, err
	}
	c := cs[0]
	return api.ChargeDetail{
		Id: c.Id, StartDate: c.StartDate, EndDate: c.EndDate, DurationMin: c.DurationMin,
		Place: c.Place, Location: c.Location,
		StartBatteryLevel: c.StartBatteryLevel, EndBatteryLevel: c.EndBatteryLevel,
		EnergyAddedKwh: c.EnergyAddedKwh, EnergyUsedKwh: c.EnergyUsedKwh, Cost: c.Cost,
		OutsideTempAvgC: c.OutsideTempAvgC, FastCharger: c.FastCharger, MaxPowerKw: c.MaxPowerKw,
		Tags: c.Tags, Note: c.Note,
		FastChargerBrand: r.brand, FastChargerType: r.typ, ConnChargeCable: r.cable,
		Samples: samples,
	}, nil
}

func (s *Store) StatsSummary(ctx context.Context, carID int32, r Range) (api.StatsSummary, error) {
	out := api.StatsSummary{From: r.From, To: r.To}
	var effAdded, effUsed *float64
	err := s.db.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(d.distance), 0), COALESCE(sum(d.duration_min), 0)::int,
		       sum(CASE WHEN d.start_rated_range_km >= d.end_rated_range_km
		                THEN (d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency END)
		FROM public.drives d JOIN public.cars c ON c.id = d.car_id
		WHERE d.car_id = $1 AND d.end_date IS NOT NULL AND d.start_date >= $2 AND d.start_date < $3`,
		carID, r.From, r.To,
	).Scan(&out.Drives.Count, &out.Drives.DistanceKm, &out.Drives.DurationMin, &out.Drives.EnergyUsedKwh)
	if err != nil {
		return out, err
	}
	if out.Drives.EnergyUsedKwh != nil && out.Drives.DistanceKm > 0.1 {
		out.Drives.EfficiencyWhPerKm = ptr(*out.Drives.EnergyUsedKwh * 1000 / out.Drives.DistanceKm)
	}

	err = s.db.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(charge_energy_added), 0)::float8,
		       sum(charge_energy_used)::float8, sum(cost)::float8,
		       -- efficiency only over sessions where both values are known
		       sum(charge_energy_added) FILTER (WHERE charge_energy_used > 0)::float8,
		       sum(charge_energy_used) FILTER (WHERE charge_energy_used > 0)::float8
		FROM public.charging_processes
		WHERE car_id = $1 AND end_date IS NOT NULL AND start_date >= $2 AND start_date < $3`,
		carID, r.From, r.To,
	).Scan(&out.Charges.Count, &out.Charges.EnergyAddedKwh, &out.Charges.EnergyUsedKwh, &out.Charges.Cost,
		&effAdded, &effUsed)
	if err != nil {
		return out, err
	}
	if effAdded != nil && effUsed != nil && *effUsed > 0 {
		out.Charges.ChargingEfficiency = ptr(min(1, *effAdded / *effUsed))
	}
	return out, nil
}

// LatestState builds a CarState from the database when no MQTT data is available.
func (s *Store) LatestState(ctx context.Context, carID int32) (map[string]any, error) {
	var (
		date                   time.Time
		lat, lng               float64
		bat, usable            *int16
		rated, est, ideal, odo *float64
		inside, outside        *float64
		climate                *bool
		state                  *string
		since, parkedSince     *time.Time
		parkedAddress          *string
		version                *string
		fl, fr, rl, rr         *float64
		tpmsAt                 *time.Time
	)
	err := s.db.QueryRow(ctx, `
		SELECT p.date, p.latitude::float8, p.longitude::float8, p.battery_level, p.usable_battery_level,
		       p.rated_battery_range_km::float8, p.est_battery_range_km::float8, p.ideal_battery_range_km::float8,
		       p.odometer, p.inside_temp::float8, p.outside_temp::float8, p.is_climate_on,
		       st.state::text, st.start_date,
		       tp.fl, tp.fr, tp.rl, tp.rr, tp.date,
		       ld.end_date, ld.address,
		       (SELECT version FROM public.updates WHERE car_id = $1 AND version IS NOT NULL
		        ORDER BY start_date DESC LIMIT 1)
		FROM public.positions p
		LEFT JOIN LATERAL (
			SELECT state, start_date FROM public.states WHERE car_id = $1 ORDER BY start_date DESC LIMIT 1
		) st ON true
		-- The last finished drive: when it ended, and the address it ended at unless that is
		-- inside a geofence (MQTT names the geofence; without MQTT the address of a geofence
		-- like Home would read as an unfamiliar place).
		LEFT JOIN LATERAL (
			SELECT d.end_date, CASE WHEN d.end_geofence_id IS NULL THEN `+addressLabel("a")+` END AS address
			FROM public.drives d
			LEFT JOIN public.addresses a ON a.id = d.end_address_id
			WHERE d.car_id = $1 AND d.end_date IS NOT NULL
			ORDER BY d.end_date DESC LIMIT 1
		) ld ON true
		-- TeslaMate fills the tire pressures only on some rows (none while the car sleeps), so they
		-- and their time come from the newest row that has any, within 30 days of the last
		-- position. The bound keeps a car without TPMS from scanning its whole history; the index
		-- predicate is repeated for the same reason as below.
		LEFT JOIN LATERAL (
			SELECT t.date, t.tpms_pressure_fl::float8 AS fl, t.tpms_pressure_fr::float8 AS fr,
			       t.tpms_pressure_rl::float8 AS rl, t.tpms_pressure_rr::float8 AS rr
			FROM public.positions t
			WHERE t.car_id = $1 AND t.ideal_battery_range_km IS NOT NULL
			  AND t.date > p.date - interval '30 days' AND t.date <= p.date
			  AND (t.tpms_pressure_fl IS NOT NULL OR t.tpms_pressure_fr IS NOT NULL
			       OR t.tpms_pressure_rl IS NOT NULL OR t.tpms_pressure_rr IS NOT NULL)
			ORDER BY t.date DESC LIMIT 1
		) tp ON true
		-- The predicate matches TeslaMate's partial index (car_id, date) WHERE ideal_battery_range_km
		-- IS NOT NULL; without it Postgres scans every position (seconds on a multi-year database).
		-- Rows without range data carry no battery values either, so nothing useful is skipped.
		WHERE p.car_id = $1 AND p.ideal_battery_range_km IS NOT NULL
		ORDER BY p.date DESC LIMIT 1`, carID,
	).Scan(&date, &lat, &lng, &bat, &usable, &rated, &est, &ideal, &odo, &inside, &outside, &climate,
		&state, &since, &fl, &fr, &rl, &rr, &tpmsAt, &parkedSince, &parkedAddress, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m := map[string]any{
		"car_id": carID, "source": "database", "updated_at": date,
		"location":      map[string]float64{"latitude": lat, "longitude": lng},
		"battery_level": intp(bat), "usable_battery_level": intp(usable),
		"rated_range_km": rated, "est_range_km": est, "ideal_range_km": ideal, "odometer_km": odo,
		"inside_temp_c": inside, "outside_temp_c": outside, "is_climate_on": climate,
		"state": state, "since": since, "parked_since": parkedSince, "parked_address": parkedAddress,
		// MQTT's version wins when present; this covers a broker that lost its retained topics.
		"software_version": version,
	}
	if fl != nil || fr != nil || rl != nil || rr != nil {
		m["tpms_bar"] = map[string]*float64{"fl": fl, "fr": fr, "rl": rl, "rr": rr}
		m["tpms_updated_at"] = tpmsAt
	}
	return m, nil
}

// ChargeSession is the TeslaMate charging process behind a charge-end notification.
type ChargeSession struct {
	ID         int64
	Start      time.Time
	End        *time.Time // nil while TeslaMate has not closed the process yet
	StartLevel *int
	EndLevel   *int
	AddedKwh   *float64
	UsedKwh    *float64 // TeslaMate computes it when it closes the process
}

// LatestChargeSession returns the car's charging process that ended at or around at: the last
// one started before at that is still open or ended at most chargeSessionSlack before it. ok
// is false when there is none (a charge TeslaMate did not record).
func (s *Store) LatestChargeSession(ctx context.Context, carID int32, at time.Time) (ChargeSession, bool, error) {
	var c ChargeSession
	var sBat, eBat *int16
	err := s.db.QueryRow(ctx, `
		SELECT id, start_date, end_date, start_battery_level, end_battery_level,
		       charge_energy_added::float8, charge_energy_used::float8
		FROM public.charging_processes
		WHERE car_id = $1 AND start_date <= $2
		ORDER BY start_date DESC, id DESC
		LIMIT 1`, carID, at).Scan(&c.ID, &c.Start, &c.End, &sBat, &eBat, &c.AddedKwh, &c.UsedKwh)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if c.End != nil && c.End.Before(at.Add(-chargeSessionSlack)) {
		return c, false, nil // an older charge: this one was not recorded
	}
	c.StartLevel, c.EndLevel = intp(sBat), intp(eBat)
	return c, true, nil
}

// chargeSessionSlack allows for the delay between TeslaMate closing a process and the live
// state the notification engine reads.
const chargeSessionSlack = 15 * time.Minute
