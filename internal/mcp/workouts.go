package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
)

const (
	sourceMCP = "mcp"

	formatConcise  = "concise"
	formatDetailed = "detailed"

	defaultListLimit = 20
	maxListLimit     = 100
)

type setInput struct {
	Weight string `json:"weight" jsonschema:"kilograms as a decimal string with at most 2 decimals, e.g. \"62.5\"; \"0\" for bodyweight"`
	Reps   int    `json:"reps"   jsonschema:"repetitions, 1 or more"`
}

type entryInput struct {
	Name string     `json:"name" jsonschema:"exercise name or alias, e.g. \"Bench press\"; an unknown name creates a new exercise"`
	Sets []setInput `json:"sets" jsonschema:"sets in the order performed; may be empty"`
}

type workoutFields struct {
	PerformedOn string       `json:"performed_on"          jsonschema:"date of the workout, YYYY-MM-DD"`
	Name        *string      `json:"name,omitempty"        jsonschema:"title of the workout, up to 2000 characters"`
	Type        string       `json:"type,omitempty"        jsonschema:"workout type; case-insensitive"`
	Kcal        *int         `json:"kcal,omitempty"        jsonschema:"kilocalories eaten that day, 0 or more"`
	ProteinG    *int         `json:"protein_g,omitempty"   jsonschema:"grams of protein eaten that day, 0 or more"`
	Note        string       `json:"note,omitempty"        jsonschema:"free-text note about the workout"`
	RawText     string       `json:"raw_text"              jsonschema:"the workout as free text, e.g. \"Bench press 80x5, 80x5, 75x6\""`
	Entries     []entryInput `json:"entries"               jsonschema:"exercises in the order performed"`
	StartedAt   *time.Time   `json:"started_at,omitempty"  jsonschema:"RFC 3339 start time; give it together with finished_at"`
	FinishedAt  *time.Time   `json:"finished_at,omitempty" jsonschema:"RFC 3339 end time, not before started_at; give it together with started_at"`
}

func (t *tools) entries(f workoutFields) []apiclient.Entry {
	entries := make([]apiclient.Entry, len(f.Entries))
	for i, e := range f.Entries {
		sets := make([]apiclient.Set, len(e.Sets))
		for j, s := range e.Sets {
			sets[j] = apiclient.Set{Weight: s.Weight, Reps: s.Reps}
		}
		entries[i] = apiclient.Entry{Name: t.trimName(e.Name), Sets: sets}
	}
	return entries
}

func (t *tools) workoutRequest(f workoutFields) apiclient.UpdateWorkoutRequest {
	return apiclient.UpdateWorkoutRequest{
		PerformedOn: f.PerformedOn, Name: t.name(f), Type: f.Type, Kcal: f.Kcal, ProteinG: f.ProteinG, Note: f.Note,
		RawText: f.RawText, Entries: t.entries(f), StartedAt: f.StartedAt, FinishedAt: f.FinishedAt,
	}
}

func (t *tools) name(f workoutFields) *string {
	if f.Name == nil {
		return nil
	}
	name := t.trimName(*f.Name)
	return &name
}

type searchWorkoutsInput struct {
	From           string `json:"from,omitempty"            jsonschema:"first day to include, YYYY-MM-DD"`
	To             string `json:"to,omitempty"              jsonschema:"last day to include, YYYY-MM-DD"`
	Type           string `json:"type,omitempty"            jsonschema:"only workouts of this type"`
	Exercise       string `json:"exercise,omitempty"        jsonschema:"exercise name or alias; keeps only workouts containing it, with only its entries"`
	Limit          int    `json:"limit,omitempty"           jsonschema:"workouts per page, 1-100, default 20"`
	Cursor         string `json:"cursor,omitempty"          jsonschema:"next_cursor of the previous page, to get the next older page"`
	ResponseFormat string `json:"response_format,omitempty" jsonschema:"concise (default) or detailed"`
}

type entryOutput struct {
	Exercise      string          `json:"exercise"`
	Sets          []apiclient.Set `json:"sets"`
	NameAsWritten string          `json:"name_as_written,omitempty"`
	Position      *int            `json:"position,omitempty"`
}

type workoutOutput struct {
	ID         int64         `json:"id"`
	Date       string        `json:"date"`
	Name       string        `json:"name"`
	Type       *string       `json:"type"`
	Note       *string       `json:"note"`
	Kcal       *int          `json:"kcal"`
	ProteinG   *int          `json:"protein_g"`
	StartedAt  *time.Time    `json:"started_at"`
	FinishedAt *time.Time    `json:"finished_at"`
	Entries    []entryOutput `json:"entries"`
	RawText    string        `json:"raw_text,omitempty"`
	Source     string        `json:"source,omitempty"`
	SourceRef  string        `json:"source_ref,omitempty"`
	UpdatedAt  *time.Time    `json:"updated_at,omitempty"`
}

type searchWorkoutsOutput struct {
	Workouts   []workoutOutput `json:"workouts"`
	HasMore    bool            `json:"has_more"`
	NextCursor *string         `json:"next_cursor"`
}

func toWorkoutOutput(w apiclient.Workout, detailed bool) workoutOutput {
	out := workoutOutput{
		ID: w.ID, Date: w.PerformedOn, Name: w.Name, Type: w.Type, Note: w.Note, Kcal: w.Kcal, ProteinG: w.ProteinG,
		StartedAt: w.StartedAt, FinishedAt: w.FinishedAt, Entries: make([]entryOutput, len(w.Entries)),
	}
	for i, e := range w.Entries {
		out.Entries[i] = entryOutput{Exercise: e.Exercise, Sets: e.Sets}
		if detailed {
			out.Entries[i].NameAsWritten = e.NameAsWritten
			out.Entries[i].Position = &w.Entries[i].Position
		}
	}
	if detailed {
		out.RawText, out.Source, out.SourceRef, out.UpdatedAt = w.RawText, w.Source, w.SourceRef, &w.UpdatedAt
	}
	return out
}

func (t *tools) listQuery(in searchWorkoutsInput) (apiclient.ListWorkoutsQuery, error) {
	q := apiclient.ListWorkoutsQuery{
		Limit: in.Limit, Before: in.Cursor, From: in.From, To: in.To, Type: in.Type, Exercise: t.trimName(in.Exercise),
	}
	if q.Limit == 0 {
		q.Limit = defaultListLimit
	}
	err := t.validate.Struct(q)
	if err != nil {
		return q, invalid(err)
	}
	return q, nil
}

func (t *tools) searchWorkouts(ctx context.Context, _ *sdk.CallToolRequest, in searchWorkoutsInput) (*sdk.CallToolResult, searchWorkoutsOutput, error) {
	userID := currentUser(ctx)
	q, err := t.listQuery(in)
	if err != nil {
		return nil, searchWorkoutsOutput{}, err
	}

	page, err := t.store.ListWorkouts(ctx, userID, q)
	if err != nil {
		if q.Before != "" && errors.Is(err, apperr.ErrInvalidRequest) {
			return nil, searchWorkoutsOutput{}, errors.New(msgInvalidCursor)
		}
		return nil, searchWorkoutsOutput{}, t.fail(ctx, userID, q.Exercise, err)
	}

	detailed := in.ResponseFormat == formatDetailed
	out := searchWorkoutsOutput{Workouts: make([]workoutOutput, len(page.Workouts)), HasMore: page.NextCursor != nil, NextCursor: page.NextCursor}
	for i, w := range page.Workouts {
		out.Workouts[i] = toWorkoutOutput(w, detailed)
	}
	return nil, out, nil
}

type saveWorkoutOutput struct {
	WorkoutID    int64     `json:"workout_id"`
	UpdatedAt    time.Time `json:"updated_at"`
	NewExercises []string  `json:"new_exercises"`
}

func toSaveOutput(resp apiclient.SaveWorkoutResponse) saveWorkoutOutput {
	if resp.NewExercises == nil {
		resp.NewExercises = []string{}
	}
	return saveWorkoutOutput{WorkoutID: resp.WorkoutID, UpdatedAt: resp.UpdatedAt, NewExercises: resp.NewExercises}
}

func (t *tools) createWorkout(ctx context.Context, _ *sdk.CallToolRequest, in workoutFields) (*sdk.CallToolResult, saveWorkoutOutput, error) {
	userID := currentUser(ctx)
	fields := t.workoutRequest(in)
	req := apiclient.SaveWorkoutRequest{
		PerformedOn: fields.PerformedOn, Name: fields.Name, Type: fields.Type, Kcal: fields.Kcal, ProteinG: fields.ProteinG, Note: fields.Note,
		RawText: fields.RawText, Entries: fields.Entries, StartedAt: fields.StartedAt, FinishedAt: fields.FinishedAt,
		Source: sourceMCP, SourceRef: uuid.NewString(),
	}
	err := t.validate.Struct(req)
	if err != nil {
		return nil, saveWorkoutOutput{}, invalid(err)
	}

	resp, err := t.store.CreateWorkout(ctx, userID, req)
	if err != nil {
		return nil, saveWorkoutOutput{}, t.fail(ctx, userID, "", err)
	}
	return nil, toSaveOutput(resp), nil
}

type updateWorkoutInput struct {
	WorkoutID int64 `json:"workout_id" jsonschema:"id of the workout to replace, from search_workouts" validate:"gt=0"`
	workoutFields
}

func (t *tools) updateWorkout(ctx context.Context, _ *sdk.CallToolRequest, in updateWorkoutInput) (*sdk.CallToolResult, saveWorkoutOutput, error) {
	userID := currentUser(ctx)
	err := t.validate.Struct(in)
	if err != nil {
		return nil, saveWorkoutOutput{}, invalid(err)
	}
	req := t.workoutRequest(in.workoutFields)
	err = t.validate.Struct(req)
	if err != nil {
		return nil, saveWorkoutOutput{}, invalid(err)
	}

	resp, err := t.store.UpdateWorkout(ctx, userID, in.WorkoutID, req)
	if err != nil {
		return nil, saveWorkoutOutput{}, t.fail(ctx, userID, "", err)
	}
	return nil, toSaveOutput(resp), nil
}

type deleteWorkoutInput struct {
	WorkoutID int64 `json:"workout_id" jsonschema:"id of the workout to delete, from search_workouts" validate:"gt=0"`
}

type deleteWorkoutOutput struct {
	Deleted   bool  `json:"deleted"`
	WorkoutID int64 `json:"workout_id"`
}

func (t *tools) deleteWorkout(ctx context.Context, _ *sdk.CallToolRequest, in deleteWorkoutInput) (*sdk.CallToolResult, deleteWorkoutOutput, error) {
	userID := currentUser(ctx)
	err := t.validate.Struct(in)
	if err != nil {
		return nil, deleteWorkoutOutput{}, invalid(err)
	}
	err = t.store.DeleteWorkout(ctx, userID, in.WorkoutID)
	if err != nil {
		return nil, deleteWorkoutOutput{}, t.fail(ctx, userID, "", err)
	}
	return nil, deleteWorkoutOutput{Deleted: true, WorkoutID: in.WorkoutID}, nil
}
