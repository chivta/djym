package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
	"gymbro/internal/workout"
)

const testUserID = 7

type fakeStore struct {
	Store
	pages       map[string]apiclient.ListWorkoutsResponse
	exercises   []apiclient.Exercise
	listErr     error
	listUsers   []int64
	listQueries []apiclient.ListWorkoutsQuery
	createUser  int64
	created     apiclient.SaveWorkoutRequest
}

func (f *fakeStore) ListWorkouts(_ context.Context, userID int64, q apiclient.ListWorkoutsQuery) (apiclient.ListWorkoutsResponse, error) {
	f.listUsers = append(f.listUsers, userID)
	f.listQueries = append(f.listQueries, q)
	if f.listErr != nil {
		return apiclient.ListWorkoutsResponse{}, f.listErr
	}
	return f.pages[q.Before], nil
}

func (f *fakeStore) ListExercises(context.Context, int64) ([]apiclient.Exercise, error) {
	return f.exercises, nil
}

func (f *fakeStore) CreateWorkout(_ context.Context, userID int64, req apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error) {
	f.createUser, f.created = userID, req
	return apiclient.SaveWorkoutResponse{WorkoutID: 99, Created: true}, nil
}

func testValidator(t *testing.T) *validator.Validate {
	t.Helper()
	v := validator.New()
	for tag, check := range map[string]validator.Func{
		"weight":       func(validator.FieldLevel) bool { return true },
		"workout_type": func(fl validator.FieldLevel) bool { return workout.IsType(fl.Field().String()) },
	} {
		if err := v.RegisterValidation(tag, check); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func connect(t *testing.T, f *fakeStore) *sdk.ClientSession {
	t.Helper()
	srv := newServer(Deps{
		Store:            f,
		Validate:         testValidator(t),
		TrimName:         strings.TrimSpace,
		NormalizeProgram: func(*string, []apiclient.ProgramEntry) bool { return true },
	})
	srv.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			return next(WithUser(ctx, testUserID), method, req)
		}
	})

	ctx := context.Background()
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func call(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func decode[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func resultText(res *sdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestToolsList(t *testing.T) {
	session := connect(t, &fakeStore{})
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	readOnly := []string{"search_workouts", "exercise_progress", "list_exercises", "list_programs"}
	destructive := []string{"delete_workout", "delete_program", "replace_exercise"}
	want := slices.Concat(readOnly, destructive, []string{"create_workout", "update_workout", "create_program", "update_program"})

	got := map[string]*sdk.Tool{}
	for _, tool := range listed.Tools {
		got[tool.Name] = tool
	}
	if len(got) != len(want) {
		t.Fatalf("tools = %d, want %d", len(got), len(want))
	}
	for _, name := range want {
		tool, ok := got[name]
		if !ok {
			t.Fatalf("missing tool %s", name)
		}
		if tool.Description == "" {
			t.Errorf("%s has no description", name)
		}
		if isRead := slices.Contains(readOnly, name); isRead != (tool.Annotations != nil && tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s ReadOnlyHint = %v, want %v", name, !isRead, isRead)
		}
		isDestructive := tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
		if isDestructive != slices.Contains(destructive, name) {
			t.Errorf("%s DestructiveHint = %v", name, isDestructive)
		}
	}
}

func TestToolsActAsCaller(t *testing.T) {
	f := &fakeStore{pages: map[string]apiclient.ListWorkoutsResponse{"": {Workouts: []apiclient.Workout{}}}}
	session := connect(t, f)

	call(t, session, "search_workouts", map[string]any{"from": "2025-01-01", "type": "push", "limit": 5})
	if len(f.listUsers) != 1 || f.listUsers[0] != testUserID {
		t.Fatalf("search users = %v, want [%d]", f.listUsers, testUserID)
	}
	if q := f.listQueries[0]; q.From != "2025-01-01" || q.Type != "push" || q.Limit != 5 {
		t.Fatalf("query = %+v", q)
	}

	res := call(t, session, "create_workout", map[string]any{
		"performed_on": "2025-01-31",
		"raw_text":     "Bench press 80x5",
		"entries":      []any{map[string]any{"name": " Bench press ", "sets": []any{map[string]any{"weight": "80", "reps": 5}}}},
	})
	if res.IsError {
		t.Fatalf("create_workout: %s", resultText(res))
	}
	if f.createUser != testUserID {
		t.Fatalf("create user = %d, want %d", f.createUser, testUserID)
	}
	if f.created.Source != "mcp" {
		t.Fatalf("source = %q, want mcp", f.created.Source)
	}
	ref, err := uuid.Parse(f.created.SourceRef)
	if err != nil || ref.Version() != 4 {
		t.Fatalf("source_ref %q is not a UUID v4: %v", f.created.SourceRef, err)
	}
	if f.created.Entries[0].Name != "Bench press" {
		t.Fatalf("entry name = %q, want trimmed", f.created.Entries[0].Name)
	}
}

func TestSearchWorkoutsFormats(t *testing.T) {
	typ, note, cursor := "push", "felt good", "next-page"
	f := &fakeStore{pages: map[string]apiclient.ListWorkoutsResponse{"": {
		Workouts: []apiclient.Workout{{
			ID: 1, Name: "Push day", PerformedOn: "2025-01-31", Type: &typ, Note: &note,
			Source: "bot", SourceRef: "ref-1", RawText: "Bench 80x5",
			Entries: []apiclient.WorkoutEntry{{Position: 1, NameAsWritten: "bench", Exercise: "Bench press", Sets: []apiclient.Set{{Weight: "80", Reps: 5}}}},
		}},
		NextCursor: &cursor,
	}}}
	session := connect(t, f)

	omitted := []string{"raw_text", "source", "source_ref", "updated_at"}
	for _, format := range []string{"", "concise", "detailed"} {
		args := map[string]any{}
		if format != "" {
			args["response_format"] = format
		}
		out := decode[map[string]any](t, call(t, session, "search_workouts", args))
		if out["has_more"] != true || out["next_cursor"] != cursor {
			t.Fatalf("%q: has_more/next_cursor = %v/%v", format, out["has_more"], out["next_cursor"])
		}
		w := out["workouts"].([]any)[0].(map[string]any)
		for _, key := range []string{"id", "date", "name", "type", "note", "kcal", "protein_g", "started_at", "finished_at", "entries"} {
			if _, ok := w[key]; !ok {
				t.Errorf("%q: missing %s", format, key)
			}
		}
		entry := w["entries"].([]any)[0].(map[string]any)
		for _, key := range omitted {
			_, present := w[key]
			if present != (format == "detailed") {
				t.Errorf("%q: %s present = %v", format, key, present)
			}
		}
		for _, key := range []string{"name_as_written", "position"} {
			_, present := entry[key]
			if present != (format == "detailed") {
				t.Errorf("%q: entry %s present = %v", format, key, present)
			}
		}
	}

	f.pages[""] = apiclient.ListWorkoutsResponse{Workouts: []apiclient.Workout{}}
	out := decode[map[string]any](t, call(t, session, "search_workouts", nil))
	if out["has_more"] != false || out["next_cursor"] != nil {
		t.Fatalf("last page: has_more/next_cursor = %v/%v", out["has_more"], out["next_cursor"])
	}
}

func TestExerciseProgress(t *testing.T) {
	sets := func(pairs ...any) []apiclient.Set {
		var out []apiclient.Set
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, apiclient.Set{Weight: pairs[i].(string), Reps: pairs[i+1].(int)})
		}
		return out
	}
	workoutOf := func(id int64, date string, s []apiclient.Set) apiclient.Workout {
		return apiclient.Workout{ID: id, PerformedOn: date, Entries: []apiclient.WorkoutEntry{{Exercise: "Bench press", Sets: s}}}
	}
	next := "page-2"
	f := &fakeStore{pages: map[string]apiclient.ListWorkoutsResponse{
		"": {
			Workouts: []apiclient.Workout{
				workoutOf(3, "2025-01-15", sets("0", 10, "0", 12)),
				workoutOf(2, "2025-01-08", sets("80", 5)),
			},
			NextCursor: &next,
		},
		next: {Workouts: []apiclient.Workout{workoutOf(1, "2025-01-01", sets("60", 5, "60", 8, "70", 3))}},
	}}
	session := connect(t, f)

	out := decode[exerciseProgressOutput](t, call(t, session, "exercise_progress", map[string]any{"exercise": "Bench press"}))

	if len(f.listQueries) != 2 || f.listQueries[0].Limit != 100 || f.listQueries[0].Exercise != "Bench press" || f.listQueries[1].Before != next {
		t.Fatalf("queries = %+v", f.listQueries)
	}
	if len(out.Sessions) != 3 {
		t.Fatalf("sessions = %d, want 3", len(out.Sessions))
	}
	var dates []string
	for _, s := range out.Sessions {
		dates = append(dates, s.Date)
	}
	if !slices.Equal(dates, []string{"2025-01-01", "2025-01-08", "2025-01-15"}) {
		t.Fatalf("dates = %v, want oldest first", dates)
	}

	first := out.Sessions[0]
	if first.WorkoutID != 1 || *first.TopSet != (apiclient.Set{Weight: "70", Reps: 3}) || first.VolumeKg != 990 || first.TotalReps != 16 || *first.BestE1RMKg != 77 {
		t.Fatalf("first session = %+v top %+v", first, *first.TopSet)
	}
	second := out.Sessions[1]
	if *second.TopSet != (apiclient.Set{Weight: "80", Reps: 5}) || second.VolumeKg != 400 || *second.BestE1RMKg != 93.3 {
		t.Fatalf("second session = %+v", second)
	}
	third := out.Sessions[2]
	if *third.TopSet != (apiclient.Set{Weight: "0", Reps: 12}) || third.VolumeKg != 0 || third.BestE1RMKg != nil || third.TotalReps != 22 {
		t.Fatalf("bodyweight session = %+v", third)
	}

	s := out.Summary
	if s.Sessions != 3 || *s.FirstDate != "2025-01-01" || *s.LastDate != "2025-01-15" {
		t.Fatalf("summary = %+v", s)
	}
	if s.BestE1RM.Kg != 93.3 || s.BestE1RM.Date != "2025-01-08" {
		t.Fatalf("best e1rm = %+v", s.BestE1RM)
	}
	if *s.HeaviestSet != (heaviestSet{Weight: "80", Reps: 5, Date: "2025-01-08"}) {
		t.Fatalf("heaviest set = %+v", s.HeaviestSet)
	}
}

func TestUnknownExerciseSuggests(t *testing.T) {
	f := &fakeStore{
		listErr: apperr.ErrExerciseNotFound,
		exercises: []apiclient.Exercise{
			{Name: "Bench press", Aliases: []string{"bench"}},
			{Name: "Bench presses"},
			{Name: "Deadlift"},
		},
	}
	session := connect(t, f)

	for _, tool := range []string{"search_workouts", "exercise_progress"} {
		res := call(t, session, tool, map[string]any{"exercise": "Bench pres"})
		text := resultText(res)
		if !res.IsError || !strings.Contains(text, `"Bench press"`) || !strings.Contains(text, `"Bench presses"`) || !strings.Contains(text, "list_exercises") {
			t.Fatalf("%s: isError=%v text=%q", tool, res.IsError, text)
		}
		if strings.Contains(text, "Deadlift") {
			t.Fatalf("%s: unrelated exercise suggested: %q", tool, text)
		}
	}
}
