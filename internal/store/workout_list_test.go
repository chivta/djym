package store

import (
	"encoding/base64"
	"errors"
	"testing"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
)

func TestCursorRoundTrip(t *testing.T) {
	cursor := encodeCursor("2026-10-03", 333)
	if cursor != "MjAyNi0xMC0wMzozMzM" {
		t.Fatalf("cursor = %q", cursor)
	}
	date, id, err := decodeCursor(cursor)
	if err != nil || date != "2026-10-03" || id != 333 {
		t.Fatalf("got %q %d %v", date, id, err)
	}
}

func TestDecodeCursorRejectsGarbage(t *testing.T) {
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	tests := []struct{ name, cursor string }{
		{"not base64", "!!!"},
		{"padded base64", "MjAyNi0xMC0wMzozMzM="},
		{"no separator", enc("2026-10-03")},
		{"bad date", enc("2026-13-40:5")},
		{"bad id", enc("2026-10-03:abc")},
		{"zero id", enc("2026-10-03:0")},
		{"negative id", enc("2026-10-03:-4")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := decodeCursor(tt.cursor)
			if !errors.Is(err, apperr.ErrInvalidRequest) {
				t.Fatalf("got %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func TestListWorkoutsFiltersPostgres(t *testing.T) {
	s, pool, ctx := localMobileStore(t)
	user := newTestUser(t, ctx, pool)
	save := func(day, typ string, names ...string) int64 {
		entries := []apiclient.Entry{}
		for _, name := range names {
			entries = append(entries, apiclient.Entry{Name: name, Sets: []apiclient.Set{{Weight: "60", Reps: 5}}})
		}
		resp, err := s.CreateWorkout(ctx, user, apiclient.SaveWorkoutRequest{PerformedOn: day, Type: typ, Source: "mobile", SourceRef: day, Entries: entries})
		if err != nil {
			t.Fatal(err)
		}
		return resp.WorkoutID
	}
	first := save("2026-01-01", "push", "Bench", "Row")
	second := save("2026-02-01", "pull", "Row")
	third := save("2026-03-01", "push", "Bench", "Squat")
	_, err := s.ReplaceExercise(ctx, user, "Press", "Bench")
	if err != nil {
		t.Fatal(err)
	}

	ids := func(q apiclient.ListWorkoutsQuery) []int64 {
		t.Helper()
		q.Limit = 10
		page, err := s.ListWorkouts(ctx, user, q)
		if err != nil {
			t.Fatal(err)
		}
		got := []int64{}
		for _, w := range page.Workouts {
			got = append(got, w.ID)
		}
		return got
	}
	check := func(name string, q apiclient.ListWorkoutsQuery, want ...int64) {
		t.Helper()
		got := ids(q)
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", name, got, want)
			}
		}
	}
	check("from inclusive", apiclient.ListWorkoutsQuery{From: "2026-02-01"}, third, second)
	check("to inclusive", apiclient.ListWorkoutsQuery{To: "2026-02-01"}, second, first)
	check("range", apiclient.ListWorkoutsQuery{From: "2026-02-01", To: "2026-02-01"}, second)
	check("type", apiclient.ListWorkoutsQuery{Type: "PUSH"}, third, first)
	check("type and range", apiclient.ListWorkoutsQuery{Type: "push", From: "2026-02-01"}, third)

	check("exercise name", apiclient.ListWorkoutsQuery{Exercise: "  bench "}, third, first)
	check("exercise alias", apiclient.ListWorkoutsQuery{Exercise: "press"}, third, first)
	page, err := s.ListWorkouts(ctx, user, apiclient.ListWorkoutsQuery{Limit: 10, Exercise: "Row"})
	if err != nil || len(page.Workouts) != 2 {
		t.Fatalf("row: %+v %v", page, err)
	}
	for _, w := range page.Workouts {
		if len(w.Entries) != 1 || w.Entries[0].Exercise != "Row" {
			t.Fatalf("entries not trimmed: %+v", w.Entries)
		}
	}
	if page.Workouts[1].ID != first || page.Workouts[1].Entries[0].Position != 2 {
		t.Fatalf("position changed: %+v", page.Workouts[1].Entries)
	}

	query := apiclient.ListWorkoutsQuery{Limit: 1, Exercise: "Bench", To: "2026-03-01"}
	paged := []int64{}
	for {
		page, err = s.ListWorkouts(ctx, user, query)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range page.Workouts {
			paged = append(paged, w.ID)
		}
		if page.NextCursor == nil {
			break
		}
		query.Before = *page.NextCursor
	}
	if len(paged) != 2 || paged[0] != third || paged[1] != first {
		t.Fatalf("paged: %v", paged)
	}

	_, err = s.ListWorkouts(ctx, user, apiclient.ListWorkoutsQuery{Limit: 10, Exercise: "Deadlift"})
	if !errors.Is(err, apperr.ErrExerciseNotFound) {
		t.Fatalf("unknown exercise: %v", err)
	}
}
