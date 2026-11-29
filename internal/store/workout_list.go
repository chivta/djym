package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
)

const (
	cursorSep  = ":"
	dateLayout = "2006-01-02"

	// listWorkouts loads one page with entries and sets in a single query: entries
	// and sets are aggregated to JSON per workout, keys matching apiclient tags.
	// ($2::text IS NULL) means first page; otherwise keyset on (performed_on, id).
	// $5..$8 are the optional from, to, workout type and resolved exercise ID filters;
	// with $8 only workouts having that exercise are listed, with only its entries.
	// trim_scale renders weights minimally (60.00 -> 60, 13.50 -> 13.5) without float64.
	selectWorkouts = `SELECT w.id, w.name, w.performed_on::text, w.workout_type, w.kcal, w.protein_g, w.note,
			w.started_at, w.finished_at, w.source, w.source_ref, w.raw_text, w.updated_at,
			COALESCE((
				SELECT json_agg(json_build_object(
					'position', we.position,
					'name_as_written', we.name_as_written,
					'exercise', e.name,
					'sets', COALESCE((
						SELECT json_agg(json_build_object('weight', trim_scale(s.weight_kg)::text, 'reps', s.reps) ORDER BY s.position)
						FROM exercise_sets s WHERE s.workout_exercise_id = we.id
					), '[]'::json)
				) ORDER BY we.position)
				FROM workout_exercises we JOIN exercises e ON e.id = we.exercise_id
				WHERE we.workout_id = w.id AND ($8::bigint IS NULL OR we.exercise_id = $8)
			), '[]'::json)
		FROM workouts w`
	listWorkouts = selectWorkouts + `
		WHERE w.user_id = $1
			AND ($2::text IS NULL OR (w.performed_on, w.id) < ($2::text::date, $3::bigint))
			AND ($5::text IS NULL OR w.performed_on >= $5::text::date)
			AND ($6::text IS NULL OR w.performed_on <= $6::text::date)
			AND ($7::text IS NULL OR w.workout_type = $7)
			AND ($8::bigint IS NULL OR EXISTS (
				SELECT 1 FROM workout_exercises f WHERE f.workout_id = w.id AND f.exercise_id = $8))
		ORDER BY w.performed_on DESC, w.id DESC
		LIMIT $4`
)

// resolveListExercise resolves a name or alias like a save does: alias first.
var resolveListExercise = `SELECT exercise_id FROM (
		SELECT exercise_id, 0 AS priority FROM exercise_aliases WHERE user_id = $1 AND alias_key = ` + norm("$2::text") + `
		UNION ALL
		SELECT id, 1 FROM exercises WHERE user_id = $1 AND name_key = ` + norm("$2::text") + `
	) r ORDER BY priority LIMIT 1`

// encodeCursor makes the opaque paging cursor for the last returned workout:
// base64url (unpadded) of "<performed_on>:<id>".
func encodeCursor(performedOn string, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(performedOn + cursorSep + strconv.FormatInt(id, 10)))
}

// decodeCursor reverses encodeCursor; any malformed cursor is apperr.ErrInvalidRequest.
func decodeCursor(cursor string) (performedOn string, id int64, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", 0, fmt.Errorf("cursor encoding: %w", apperr.ErrInvalidRequest)
	}
	date, idText, found := strings.Cut(string(raw), cursorSep)
	if !found {
		return "", 0, fmt.Errorf("cursor shape: %w", apperr.ErrInvalidRequest)
	}
	_, err = time.Parse(dateLayout, date)
	if err != nil {
		return "", 0, fmt.Errorf("cursor date: %w", apperr.ErrInvalidRequest)
	}
	id, err = strconv.ParseInt(idText, 10, 64)
	if err != nil || id <= 0 {
		return "", 0, fmt.Errorf("cursor id: %w", apperr.ErrInvalidRequest)
	}
	return date, id, nil
}

// ListWorkouts returns up to q.Limit workouts of a user, newest first by
// (performed_on, id), strictly older than the q.Before cursor ("" for the first
// page) and matching the optional q.From, q.To and q.Type filters. With
// q.Exercise (a name or alias) only workouts having it are listed, each with
// just its entries; an exercise that resolves to nothing is
// apperr.ErrExerciseNotFound. NextCursor is set only when older workouts remain.
// An unknown user yields an empty page. Costs one query regardless of page size,
// plus one lookup when q.Exercise is set.
func (s *Store) ListWorkouts(ctx context.Context, userID int64, q apiclient.ListWorkoutsQuery) (apiclient.ListWorkoutsResponse, error) {
	var beforeDate *string
	var beforeID int64
	if q.Before != "" {
		date, id, err := decodeCursor(q.Before)
		if err != nil {
			return apiclient.ListWorkoutsResponse{}, err
		}
		beforeDate, beforeID = &date, id
	}

	var exerciseID *int64
	if q.Exercise != "" {
		var id int64
		err := s.pool.QueryRow(ctx, resolveListExercise, userID, q.Exercise).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return apiclient.ListWorkoutsResponse{}, fmt.Errorf("list workouts exercise %q: %w", q.Exercise, apperr.ErrExerciseNotFound)
		}
		if err != nil {
			return apiclient.ListWorkoutsResponse{}, fmt.Errorf("resolve exercise: %w", err)
		}
		exerciseID = &id
	}
	workoutType := canonicalType(q.Type)

	// One extra row tells whether another page exists.
	rows, err := s.pool.Query(ctx, listWorkouts, userID, beforeDate, beforeID, q.Limit+1,
		optional(q.From), optional(q.To), optional(workoutType), exerciseID)
	if err != nil {
		return apiclient.ListWorkoutsResponse{}, fmt.Errorf("list workouts: %w", err)
	}
	defer rows.Close()

	resp := apiclient.ListWorkoutsResponse{Workouts: []apiclient.Workout{}}
	for rows.Next() {
		var w apiclient.Workout
		err = rows.Scan(&w.ID, &w.Name, &w.PerformedOn, &w.Type, &w.Kcal, &w.ProteinG, &w.Note,
			&w.StartedAt, &w.FinishedAt, &w.Source, &w.SourceRef, &w.RawText, &w.UpdatedAt, &w.Entries)
		if err != nil {
			return apiclient.ListWorkoutsResponse{}, fmt.Errorf("scan workout: %w", err)
		}
		w.UpdatedAt = w.UpdatedAt.UTC()
		w.StartedAt = utc(w.StartedAt)
		w.FinishedAt = utc(w.FinishedAt)
		resp.Workouts = append(resp.Workouts, w)
	}
	err = rows.Err()
	if err != nil {
		return apiclient.ListWorkoutsResponse{}, fmt.Errorf("list workouts: %w", err)
	}

	if len(resp.Workouts) > q.Limit {
		resp.Workouts = resp.Workouts[:q.Limit]
		last := resp.Workouts[q.Limit-1]
		cursor := encodeCursor(last.PerformedOn, last.ID)
		resp.NextCursor = &cursor
	}
	return resp, nil
}

// optional maps an empty filter to a SQL NULL.
func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// utc converts a non-nil time to UTC so it marshals as RFC 3339 with a Z suffix.
func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
