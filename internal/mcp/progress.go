package mcp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
)

const (
	progressPageSize = maxListLimit
	// epleyRepsDivisor is the Epley estimate: weight * (1 + reps/30).
	epleyRepsDivisor = 30
	e1rmRounding     = 10
	volumeRounding   = 100
)

type exerciseProgressInput struct {
	Exercise string `json:"exercise"       jsonschema:"exercise name or alias, e.g. \"Bench press\""`
	From     string `json:"from,omitempty" jsonschema:"first day to include, YYYY-MM-DD"`
	To       string `json:"to,omitempty"   jsonschema:"last day to include, YYYY-MM-DD"`
}

type progressSession struct {
	Date       string          `json:"date"`
	WorkoutID  int64           `json:"workout_id"`
	Sets       []apiclient.Set `json:"sets"`
	TopSet     *apiclient.Set  `json:"top_set"`
	VolumeKg   float64         `json:"volume_kg"`
	BestE1RMKg *float64        `json:"best_e1rm_kg"`
	TotalReps  int             `json:"total_reps"`
}

type bestE1RM struct {
	Kg   float64 `json:"kg"`
	Date string  `json:"date"`
}

type heaviestSet struct {
	Weight string `json:"weight"`
	Reps   int    `json:"reps"`
	Date   string `json:"date"`
}

type progressSummary struct {
	Sessions    int          `json:"sessions"`
	FirstDate   *string      `json:"first_date"`
	LastDate    *string      `json:"last_date"`
	BestE1RM    *bestE1RM    `json:"best_e1rm"`
	HeaviestSet *heaviestSet `json:"heaviest_top_set"`
}

type exerciseProgressOutput struct {
	Exercise string            `json:"exercise"`
	Sessions []progressSession `json:"sessions"`
	Summary  progressSummary   `json:"summary"`
}

func (t *tools) exerciseProgress(ctx context.Context, _ *sdk.CallToolRequest, in exerciseProgressInput) (*sdk.CallToolResult, exerciseProgressOutput, error) {
	userID := currentUser(ctx)
	q := apiclient.ListWorkoutsQuery{Limit: progressPageSize, From: in.From, To: in.To, Exercise: t.trimName(in.Exercise)}
	if q.Exercise == "" {
		return nil, exerciseProgressOutput{}, errors.New(`exercise is required: an exercise name or alias, e.g. exercise: "Bench press"`)
	}
	err := t.validate.Struct(q)
	if err != nil {
		return nil, exerciseProgressOutput{}, invalid(err)
	}
	if q.From != "" && q.To != "" && q.From > q.To {
		return nil, exerciseProgressOutput{}, errors.New(msgFromAfterTo)
	}

	var workouts []apiclient.Workout
	for {
		page, err := t.store.ListWorkouts(ctx, userID, q)
		if err != nil {
			return nil, exerciseProgressOutput{}, t.fail(ctx, userID, q.Exercise, err)
		}
		workouts = append(workouts, page.Workouts...)
		if page.NextCursor == nil {
			break
		}
		q.Before = *page.NextCursor
	}
	slices.Reverse(workouts)

	out := exerciseProgressOutput{Exercise: q.Exercise, Sessions: make([]progressSession, 0, len(workouts))}
	for _, w := range workouts {
		session, err := newSession(w)
		if err != nil {
			return nil, exerciseProgressOutput{}, t.fail(ctx, userID, q.Exercise, err)
		}
		out.Sessions = append(out.Sessions, session)
	}
	out.Summary = summarize(out.Sessions)
	return nil, out, nil
}

func newSession(w apiclient.Workout) (progressSession, error) {
	session := progressSession{Date: w.PerformedOn, WorkoutID: w.ID, Sets: []apiclient.Set{}}
	var topWeight float64
	var volume float64
	for _, e := range w.Entries {
		session.Sets = append(session.Sets, e.Sets...)
	}
	for _, s := range session.Sets {
		weight, err := strconv.ParseFloat(s.Weight, 64)
		if err != nil {
			return session, fmt.Errorf("parse weight %q: %w", s.Weight, err)
		}
		volume += weight * float64(s.Reps)
		session.TotalReps += s.Reps
		if session.TopSet == nil || weight > topWeight || (weight == topWeight && s.Reps > session.TopSet.Reps) {
			top := s
			session.TopSet, topWeight = &top, weight
		}
		if weight > 0 {
			e1rm := roundTo(weight*(1+float64(s.Reps)/epleyRepsDivisor), e1rmRounding)
			if session.BestE1RMKg == nil || e1rm > *session.BestE1RMKg {
				session.BestE1RMKg = &e1rm
			}
		}
	}
	session.VolumeKg = roundTo(volume, volumeRounding)
	return session, nil
}

func roundTo(v, scale float64) float64 { return math.Round(v*scale) / scale }

// summarize keeps the earliest session on ties: sessions arrive oldest first.
func summarize(sessions []progressSession) progressSummary {
	summary := progressSummary{Sessions: len(sessions)}
	if len(sessions) == 0 {
		return summary
	}
	first, last := sessions[0].Date, sessions[len(sessions)-1].Date
	summary.FirstDate, summary.LastDate = &first, &last

	var heaviestWeight float64
	for _, s := range sessions {
		if s.BestE1RMKg != nil && (summary.BestE1RM == nil || *s.BestE1RMKg > summary.BestE1RM.Kg) {
			summary.BestE1RM = &bestE1RM{Kg: *s.BestE1RMKg, Date: s.Date}
		}
		if s.TopSet == nil {
			continue
		}
		weight, _ := strconv.ParseFloat(s.TopSet.Weight, 64)
		if summary.HeaviestSet == nil || weight > heaviestWeight || (weight == heaviestWeight && s.TopSet.Reps > summary.HeaviestSet.Reps) {
			summary.HeaviestSet = &heaviestSet{Weight: s.TopSet.Weight, Reps: s.TopSet.Reps, Date: s.Date}
			heaviestWeight = weight
		}
	}
	return summary
}
