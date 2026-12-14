package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tesymate/tesymate-server/internal/api"
)

// Tags, notes and place rules on TeslaMate records (schema in migrate/sql/0004_tags.sql).

var (
	ErrConflict = errors.New("conflict")
	colorRe     = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

// InvalidError is a client mistake the API reports as 400.
type InvalidError struct{ Msg string }

func (e InvalidError) Error() string { return e.Msg }

func invalid(format string, a ...any) error { return InvalidError{fmt.Sprintf(format, a...)} }

// itemKind is the one place that knows where each taggable kind lives in TeslaMate's schema.
// A new kind needs an entry here and a row in tesymate.item_kinds.
type itemKind struct {
	table string // finished records have end_date set; car_id, start_date and id exist on all
	// ruleMatch is true when rule r matches record x.
	ruleMatch string
}

var itemKinds = map[string]itemKind{
	KindDrive: {
		table: "public.drives",
		ruleMatch: `(r.match = 'start' AND (x.start_geofence_id = r.geofence_id OR x.start_address_id = r.address_id))
		         OR (r.match = 'end' AND (x.end_geofence_id = r.geofence_id OR x.end_address_id = r.address_id))`,
	},
	KindCharge: {
		table:     "public.charging_processes",
		ruleMatch: `r.match = 'location' AND (x.geofence_id = r.geofence_id OR x.address_id = r.address_id)`,
	},
}

// itemKindNames is itemKinds' keys in a fixed order.
var itemKindNames = []string{KindDrive, KindCharge}

func lookupKind(kind string) (itemKind, error) {
	k, ok := itemKinds[kind]
	if !ok {
		return k, invalid("unknown record kind %q", kind)
	}
	return k, nil
}

// TagFilter keeps records that carry any of TagIDs, or no tag at all when Untagged is set.
type TagFilter struct {
	TagIDs   []int32
	Untagged bool
}

func (f TagFilter) Active() bool { return len(f.TagIDs) > 0 || f.Untagged }

// ParseTagFilter reads the `tags` and `untagged` query parameters.
func ParseTagFilter(tags *string, untagged *bool) (TagFilter, error) {
	var f TagFilter
	if untagged != nil {
		f.Untagged = *untagged
	}
	if tags == nil || strings.TrimSpace(*tags) == "" {
		return f, nil
	}
	for _, p := range strings.Split(*tags, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 32)
		if err != nil || id < 1 {
			return f, invalid("tags must be comma-separated tag ids")
		}
		if !slices.Contains(f.TagIDs, int32(id)) {
			f.TagIDs = append(f.TagIDs, int32(id))
		}
	}
	return f, nil
}

// tagFilterSQL is a condition on the record (kindExpr, idExpr). tagsArg and untaggedArg are the
// positions of the filter's TagIDs (int[], NULL when empty) and Untagged (bool) parameters.
func tagFilterSQL(kindExpr, idExpr string, tagsArg, untaggedArg int) string {
	return fmt.Sprintf(`(($%[3]d::int[] IS NULL AND NOT $%[4]d::bool)
		OR ($%[3]d::int[] IS NOT NULL AND EXISTS (SELECT 1 FROM tesymate.item_tags ft
			WHERE ft.kind = %[1]s AND ft.item_id = %[2]s AND ft.tag_id = ANY($%[3]d::int[])))
		OR ($%[4]d::bool AND NOT EXISTS (SELECT 1 FROM tesymate.item_tags ft
			WHERE ft.kind = %[1]s AND ft.item_id = %[2]s)))`, kindExpr, idExpr, tagsArg, untaggedArg)
}

// args returns the TagIDs and Untagged parameters for tagFilterSQL.
func (f TagFilter) args() (any, bool) {
	if len(f.TagIDs) == 0 {
		return nil, f.Untagged
	}
	return f.TagIDs, f.Untagged
}

// annotations loads tags and notes for records of one kind.
func (s *Store) annotations(ctx context.Context, kind string, ids []int64) (map[int64]api.ItemAnnotations, error) {
	out := make(map[int64]api.ItemAnnotations, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for _, id := range ids {
		out[id] = api.ItemAnnotations{Tags: []api.TagRef{}}
	}
	rows, err := s.db.Query(ctx, `
		SELECT it.item_id, t.id, t.name, t.color, it.source
		FROM tesymate.item_tags it JOIN tesymate.tags t ON t.id = it.tag_id
		WHERE it.kind = $1 AND it.item_id = ANY($2)
		ORDER BY t.sort, t.name, t.id`, kind, ids)
	if err != nil {
		return nil, err
	}
	var itemID int64
	var ref api.TagRef
	var source string
	_, err = pgx.ForEachRow(rows, []any{&itemID, &ref.Id, &ref.Name, &ref.Color, &source}, func() error {
		a := out[itemID]
		r := ref
		r.Source = ptr(api.TagRefSource(source))
		a.Tags = append(a.Tags, r)
		out[itemID] = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT item_id, note FROM tesymate.item_notes WHERE kind = $1 AND item_id = ANY($2)`, kind, ids)
	if err != nil {
		return nil, err
	}
	var note string
	_, err = pgx.ForEachRow(rows, []any{&itemID, &note}, func() error {
		a := out[itemID]
		a.Note = ptr(note)
		out[itemID] = a
		return nil
	})
	return out, err
}

func (s *Store) annotateDrives(ctx context.Context, ds []api.Drive) error {
	ids := make([]int64, len(ds))
	for i, d := range ds {
		ids[i] = d.Id
	}
	ann, err := s.annotations(ctx, KindDrive, ids)
	if err != nil {
		return err
	}
	for i := range ds {
		a := ann[ds[i].Id]
		ds[i].Tags, ds[i].Note = &a.Tags, a.Note
	}
	return nil
}

func (s *Store) annotateCharges(ctx context.Context, cs []api.Charge) error {
	ids := make([]int64, len(cs))
	for i, c := range cs {
		ids[i] = c.Id
	}
	ann, err := s.annotations(ctx, KindCharge, ids)
	if err != nil {
		return err
	}
	for i := range cs {
		a := ann[cs[i].Id]
		cs[i].Tags, cs[i].Note = &a.Tags, a.Note
	}
	return nil
}

// ---- Tags ----

const tagSelect = `
	SELECT t.id, t.name, t.color, t.sort,
	       (SELECT count(*)::int FROM tesymate.item_tags it
	        JOIN public.drives x ON x.id = it.item_id AND x.car_id = t.car_id AND x.end_date IS NOT NULL
	        WHERE it.tag_id = t.id AND it.kind = 'drive'),
	       (SELECT count(*)::int FROM tesymate.item_tags it
	        JOIN public.charging_processes x ON x.id = it.item_id AND x.car_id = t.car_id AND x.end_date IS NOT NULL
	        WHERE it.tag_id = t.id AND it.kind = 'charge')
	FROM tesymate.tags t`

func scanTag(row pgx.CollectableRow) (api.Tag, error) {
	var t api.Tag
	err := row.Scan(&t.Id, &t.Name, &t.Color, &t.Sort, &t.Drives, &t.Charges)
	return t, err
}

func (s *Store) Tags(ctx context.Context, carID int32) ([]api.Tag, error) {
	rows, err := s.db.Query(ctx, tagSelect+` WHERE t.car_id = $1 ORDER BY t.sort, t.name, t.id`, carID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTag)
}

func (s *Store) Tag(ctx context.Context, carID, tagID int32) (api.Tag, error) {
	rows, err := s.db.Query(ctx, tagSelect+` WHERE t.car_id = $1 AND t.id = $2`, carID, tagID)
	if err != nil {
		return api.Tag{}, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, scanTag)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func cleanTagName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 40 {
		return "", invalid("tag name must be 1 to 40 characters")
	}
	return name, nil
}

func checkColor(c string) error {
	if !colorRe.MatchString(c) {
		return invalid("color must look like #RRGGBB")
	}
	return nil
}

func (s *Store) CreateTag(ctx context.Context, carID int32, in api.TagInput) (api.Tag, error) {
	name, err := cleanTagName(in.Name)
	if err != nil {
		return api.Tag{}, err
	}
	color := "#8E8E93"
	if in.Color != nil {
		if err := checkColor(*in.Color); err != nil {
			return api.Tag{}, err
		}
		color = *in.Color
	}
	sort := 0
	if in.Sort != nil {
		sort = *in.Sort
	} else if err := s.db.QueryRow(ctx,
		`SELECT COALESCE(max(sort) + 1, 0) FROM tesymate.tags WHERE car_id = $1`, carID).Scan(&sort); err != nil {
		return api.Tag{}, err
	}
	var id int32
	err = s.db.QueryRow(ctx, `INSERT INTO tesymate.tags (car_id, name, color, sort) VALUES ($1, $2, $3, $4) RETURNING id`,
		carID, name, color, sort).Scan(&id)
	if err != nil {
		return api.Tag{}, mapPgError(err)
	}
	return s.Tag(ctx, carID, id)
}

func (s *Store) UpdateTag(ctx context.Context, carID, tagID int32, in api.TagUpdate) (api.Tag, error) {
	var name *string
	if in.Name != nil {
		n, err := cleanTagName(*in.Name)
		if err != nil {
			return api.Tag{}, err
		}
		name = &n
	}
	if in.Color != nil {
		if err := checkColor(*in.Color); err != nil {
			return api.Tag{}, err
		}
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE tesymate.tags SET name = COALESCE($3, name), color = COALESCE($4, color), sort = COALESCE($5, sort)
		WHERE car_id = $1 AND id = $2`, carID, tagID, name, in.Color, in.Sort)
	if err != nil {
		return api.Tag{}, mapPgError(err)
	}
	if tag.RowsAffected() == 0 {
		return api.Tag{}, ErrNotFound
	}
	return s.Tag(ctx, carID, tagID)
}

func (s *Store) DeleteTag(ctx context.Context, carID, tagID int32) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM tesymate.tags WHERE car_id = $1 AND id = $2`, carID, tagID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

func mapPgError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return fmt.Errorf("%w: a tag with this name already exists", ErrConflict)
	}
	return err
}

// ---- Tags and notes on records ----

func (s *Store) itemExists(ctx context.Context, carID int32, kind string, itemID int64) error {
	k, err := lookupKind(kind)
	if err != nil {
		return err
	}
	var ok bool
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+k.table+` WHERE car_id = $1 AND id = $2)`, carID, itemID).Scan(&ok)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return err
}

func (s *Store) ItemAnnotations(ctx context.Context, kind string, itemID int64) (api.ItemAnnotations, error) {
	ann, err := s.annotations(ctx, kind, []int64{itemID})
	return ann[itemID], err
}

// SetItemTags replaces a record's tags. Tags that stay keep their source.
func (s *Store) SetItemTags(ctx context.Context, carID int32, kind string, itemID int64, tagIDs []int32) (api.ItemAnnotations, error) {
	if err := s.itemExists(ctx, carID, kind, itemID); err != nil {
		return api.ItemAnnotations{}, err
	}
	ids := []int32{}
	for _, id := range tagIDs {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var known int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM tesymate.tags WHERE car_id = $1 AND id = ANY($2)`,
			carID, ids).Scan(&known); err != nil {
			return err
		}
		if known != len(ids) {
			return invalid("unknown tag id for this car")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tesymate.item_tags WHERE kind = $1 AND item_id = $2 AND tag_id <> ALL($3)`,
			kind, itemID, ids); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO tesymate.item_tags (tag_id, kind, item_id, source)
			SELECT unnest($3::int[]), $1, $2, 'manual'
			ON CONFLICT DO NOTHING`, kind, itemID, ids)
		return err
	})
	if err != nil {
		return api.ItemAnnotations{}, err
	}
	return s.ItemAnnotations(ctx, kind, itemID)
}

// SetItemNote sets a record's note; an empty note removes it.
func (s *Store) SetItemNote(ctx context.Context, carID int32, kind string, itemID int64, note *string) (api.ItemAnnotations, error) {
	if err := s.itemExists(ctx, carID, kind, itemID); err != nil {
		return api.ItemAnnotations{}, err
	}
	text := ""
	if note != nil {
		text = strings.TrimSpace(*note)
	}
	var err error
	switch {
	case utf8.RuneCountInString(text) > 1000:
		return api.ItemAnnotations{}, invalid("note must be at most 1000 characters")
	case text == "":
		_, err = s.db.Exec(ctx, `DELETE FROM tesymate.item_notes WHERE kind = $1 AND item_id = $2`, kind, itemID)
	default:
		_, err = s.db.Exec(ctx, `
			INSERT INTO tesymate.item_notes (kind, item_id, note) VALUES ($1, $2, $3)
			ON CONFLICT (kind, item_id) DO UPDATE SET note = EXCLUDED.note, updated_at = now()`, kind, itemID, text)
	}
	if err != nil {
		return api.ItemAnnotations{}, err
	}
	return s.ItemAnnotations(ctx, kind, itemID)
}

// ApplyTag puts a tag on every finished record of the given kinds that started in r.
func (s *Store) ApplyTag(ctx context.Context, carID, tagID int32, r Range, kinds []string) (int, error) {
	if _, err := s.Tag(ctx, carID, tagID); err != nil {
		return 0, err
	}
	if len(kinds) == 0 {
		kinds = itemKindNames
	}
	total := 0
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		for _, kind := range kinds {
			k, err := lookupKind(kind)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `
				INSERT INTO tesymate.item_tags (tag_id, kind, item_id, source)
				SELECT $2, $3, x.id, 'manual' FROM `+k.table+` x
				WHERE x.car_id = $1 AND x.end_date IS NOT NULL AND x.start_date >= $4 AND x.start_date < $5
				ON CONFLICT DO NOTHING`, carID, tagID, kind, r.From.UTC(), r.To.UTC())
			if err != nil {
				return err
			}
			total += int(tag.RowsAffected())
		}
		return nil
	})
	return total, err
}

// TagSummary totals the finished drives and charges that carry a tag.
func (s *Store) TagSummary(ctx context.Context, carID, tagID int32) (api.TagSummary, error) {
	t, err := s.Tag(ctx, carID, tagID)
	if err != nil {
		return api.TagSummary{}, err
	}
	out := api.TagSummary{Tag: api.TagRef{Id: t.Id, Name: t.Name, Color: t.Color}}
	var dFirst, dLast, cFirst, cLast *time.Time
	err = s.db.QueryRow(ctx, `
		SELECT count(*)::int, COALESCE(sum(d.distance), 0)::float8, COALESCE(sum(d.duration_min), 0)::int,
		       sum(CASE WHEN c.efficiency IS NOT NULL AND d.start_rated_range_km >= d.end_rated_range_km
		                THEN (d.start_rated_range_km - d.end_rated_range_km)::float8 * c.efficiency END),
		       min(d.start_date), max(d.end_date)
		FROM tesymate.item_tags it
		JOIN public.drives d ON d.id = it.item_id AND d.car_id = $1 AND d.end_date IS NOT NULL
		JOIN public.cars c ON c.id = d.car_id
		WHERE it.kind = 'drive' AND it.tag_id = $2`, carID, tagID,
	).Scan(&out.Drives, &out.DistanceKm, &out.DrivingMinutes, &out.EnergyUsedKwh, &dFirst, &dLast)
	if err != nil {
		return out, err
	}
	err = s.db.QueryRow(ctx, `
		SELECT count(*)::int, COALESCE(sum(cp.charge_energy_added), 0)::float8, sum(cp.cost)::float8,
		       min(cp.start_date), max(cp.end_date)
		FROM tesymate.item_tags it
		JOIN public.charging_processes cp ON cp.id = it.item_id AND cp.car_id = $1 AND cp.end_date IS NOT NULL
		WHERE it.kind = 'charge' AND it.tag_id = $2`, carID, tagID,
	).Scan(&out.Charges, &out.EnergyAddedKwh, &out.Cost, &cFirst, &cLast)
	if err != nil {
		return out, err
	}
	out.FirstDate, out.LastDate = earliest(dFirst, cFirst), latest(dLast, cLast)
	return out, nil
}

func earliest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.Before(*a)) {
		a = b
	}
	if a != nil {
		return ptr(a.UTC())
	}
	return nil
}

func latest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		a = b
	}
	if a != nil {
		return ptr(a.UTC())
	}
	return nil
}

// ---- Rules ----

var ruleSelect = `
	SELECT r.id, r.tag_id, r.kind, r.match, r.geofence_id, r.address_id,
	       ` + placeLabel("g", "a") + `, r.enabled
	FROM tesymate.tag_rules r
	JOIN tesymate.tags t ON t.id = r.tag_id
	LEFT JOIN public.geofences g ON g.id = r.geofence_id
	LEFT JOIN public.addresses a ON a.id = r.address_id`

func scanRule(row pgx.CollectableRow) (api.TagRule, error) {
	var r api.TagRule
	err := row.Scan(&r.Id, &r.TagId, &r.Kind, &r.Match, &r.GeofenceId, &r.AddressId, &r.PlaceLabel, &r.Enabled)
	return r, err
}

func (s *Store) TagRules(ctx context.Context, carID int32) ([]api.TagRule, error) {
	rows, err := s.db.Query(ctx, ruleSelect+` WHERE t.car_id = $1 ORDER BY t.sort, t.name, r.id`, carID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRule)
}

func (s *Store) tagRule(ctx context.Context, carID, ruleID int32) (api.TagRule, error) {
	rows, err := s.db.Query(ctx, ruleSelect+` WHERE t.car_id = $1 AND r.id = $2`, carID, ruleID)
	if err != nil {
		return api.TagRule{}, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRule)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func (s *Store) CreateTagRule(ctx context.Context, carID int32, in api.TagRuleInput) (api.TagRule, error) {
	kind, match := string(in.Kind), string(in.Match)
	k, err := lookupKind(kind)
	if err != nil {
		return api.TagRule{}, err
	}
	if (in.GeofenceId == nil) == (in.AddressId == nil) {
		return api.TagRule{}, invalid("give exactly one of geofence_id and address_id")
	}
	var supported bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tesymate.rule_matches WHERE kind = $1 AND match = $2)`,
		kind, match).Scan(&supported); err != nil {
		return api.TagRule{}, err
	}
	if !supported {
		return api.TagRule{}, invalid("%s rules cannot match %q", kind, match)
	}
	if _, err := s.Tag(ctx, carID, in.TagId); errors.Is(err, ErrNotFound) {
		return api.TagRule{}, invalid("unknown tag id for this car")
	} else if err != nil {
		return api.TagRule{}, err
	}
	// Bring the rule watermark up to date first, so the new rule does not reach back to records
	// that finished before it existed (unless apply_to_past asks for that).
	if err := s.ApplyTagRules(ctx, carID); err != nil {
		return api.TagRule{}, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	var id int32
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO tesymate.tag_rules (tag_id, kind, match, geofence_id, address_id, enabled)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			in.TagId, kind, match, in.GeofenceId, in.AddressId, enabled).Scan(&id); err != nil {
			return err
		}
		if in.ApplyToPast == nil || !*in.ApplyToPast || !enabled {
			return nil
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO tesymate.item_tags (tag_id, kind, item_id, source)
			SELECT r.tag_id, r.kind, x.id, 'rule'
			FROM tesymate.tag_rules r, `+k.table+` x
			WHERE r.id = $1 AND x.car_id = $2 AND x.end_date IS NOT NULL AND (`+k.ruleMatch+`)
			ON CONFLICT DO NOTHING`, id, carID)
		return err
	})
	if err != nil {
		return api.TagRule{}, err
	}
	return s.tagRule(ctx, carID, id)
}

func (s *Store) UpdateTagRule(ctx context.Context, carID, ruleID int32, enabled bool) (api.TagRule, error) {
	if _, err := s.tagRule(ctx, carID, ruleID); err != nil {
		return api.TagRule{}, err
	}
	// As on create: a rule turned on must not reach back past the watermark.
	if enabled {
		if err := s.ApplyTagRules(ctx, carID); err != nil {
			return api.TagRule{}, err
		}
	}
	if _, err := s.db.Exec(ctx, `UPDATE tesymate.tag_rules SET enabled = $2 WHERE id = $1`, ruleID, enabled); err != nil {
		return api.TagRule{}, err
	}
	return s.tagRule(ctx, carID, ruleID)
}

func (s *Store) DeleteTagRule(ctx context.Context, carID, ruleID int32) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM tesymate.tag_rules r USING tesymate.tags t
		WHERE r.id = $2 AND t.id = r.tag_id AND t.car_id = $1`, carID, ruleID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// ruleLockID namespaces the per-car advisory lock that serializes rule runs.
const ruleLockID = 7_318_220

// ApplyTagRules runs the car's enabled rules over finished records the rules have not seen yet,
// then moves the watermark. Each record is seen once, so a rule tag removed by hand stays removed.
// The first run for a car only sets the watermark: rules never reach back by themselves.
func (s *Store) ApplyTagRules(ctx context.Context, carID int32) error {
	// Cheap check without a transaction: is there anything new for any kind?
	pending := false
	for _, kind := range itemKindNames {
		var last *int32
		var maxID int32
		err := s.db.QueryRow(ctx, `
			SELECT (SELECT last_item_id FROM tesymate.tag_rule_state WHERE car_id = $1 AND kind = $2),
			       (SELECT COALESCE(max(id), 0) FROM `+itemKinds[kind].table+` WHERE car_id = $1 AND end_date IS NOT NULL)`,
			carID, kind).Scan(&last, &maxID)
		if err != nil {
			return err
		}
		if last == nil || maxID > *last {
			pending = true
		}
	}
	if !pending {
		return nil
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, ruleLockID, int32(carID)); err != nil {
			return err
		}
		for _, kind := range itemKindNames {
			k := itemKinds[kind]
			var last *int32
			var maxID int32
			err := tx.QueryRow(ctx, `
				SELECT (SELECT last_item_id FROM tesymate.tag_rule_state WHERE car_id = $1 AND kind = $2),
				       (SELECT COALESCE(max(id), 0) FROM `+k.table+` WHERE car_id = $1 AND end_date IS NOT NULL)`,
				carID, kind).Scan(&last, &maxID)
			if err != nil {
				return err
			}
			if last != nil && maxID <= *last {
				continue
			}
			if last != nil {
				if _, err := tx.Exec(ctx, `
					INSERT INTO tesymate.item_tags (tag_id, kind, item_id, source)
					SELECT DISTINCT r.tag_id, r.kind, x.id, 'rule'
					FROM `+k.table+` x
					JOIN tesymate.tag_rules r ON r.kind = $2 AND r.enabled
					JOIN tesymate.tags t ON t.id = r.tag_id AND t.car_id = x.car_id
					WHERE x.car_id = $1 AND x.end_date IS NOT NULL AND x.id > $3 AND x.id <= $4
					  AND (`+k.ruleMatch+`)
					ON CONFLICT DO NOTHING`, carID, kind, *last, maxID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO tesymate.tag_rule_state (car_id, kind, last_item_id) VALUES ($1, $2, $3)
				ON CONFLICT (car_id, kind) DO UPDATE SET last_item_id = EXCLUDED.last_item_id`,
				carID, kind, maxID); err != nil {
				return err
			}
		}
		return nil
	})
}
