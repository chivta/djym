package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/go-playground/validator/v10"
	"github.com/rs/zerolog/log"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
	"gymbro/internal/similarity"
	"gymbro/internal/workout"
)

const maxSuggestions = 5

const (
	msgInternal      = "Something went wrong on the server; try again later."
	msgInvalidCursor = `cursor is not valid: pass next_cursor exactly as returned by the previous search_workouts call, e.g. cursor: "MjAyNS0wMS0zMToxMg"`
	msgFromAfterTo   = `from must not be after to, e.g. from: "2025-01-01", to: "2025-01-31"`
	msgProgramRules  = "invalid program: name must be 1-%d characters; entries must hold 1-%d items, each with a name (1-%d characters) and set_count 1-%d; " +
		"target_reps, or both target_reps_min and target_reps_max with min not above max, are optional and between 1 and %d, and target_reps cannot be combined with a range. " +
		`Example: name: "Push A", entries: [{"name": "Bench press", "set_count": 3, "target_reps_min": 6, "target_reps_max": 8}]`
)

var knownErrors = []struct {
	err *apperr.AppError
	msg string
}{
	{apperr.ErrWorkoutNotFound, "Workout not found: use search_workouts to find the id of one of your workouts, then retry, e.g. workout_id: 123."},
	{apperr.ErrProgramNotFound, "Program not found: use list_programs to find the id of one of your programs, then retry, e.g. program_id: \"0b9f6c0e-5d4a-4f6e-9a57-2f1d3c1d9e11\"."},
	{apperr.ErrSameExercise, `bad_name and correct_name are the same exercise, so there is nothing to replace. Use two different names, e.g. bad_name: "Bench pres", correct_name: "Bench press".`},
	{apperr.ErrBadNameIsAlias, "bad_name is already an alias of an exercise, so that spelling is already fixed. Call list_exercises to see the aliases, then use the exercise name itself, e.g. bad_name: \"Bench pres\", correct_name: \"Bench press\"."},
	{apperr.ErrConflict, "The record changed since you read it, or clashes with existing data: read it again (list_programs or search_workouts) and retry with the fresh values, e.g. call list_programs, then resend with its expected_updated_at: \"2025-01-31T18:00:00Z\"."},
	{apperr.ErrInvalidRequest, "The request was rejected as invalid: check the field formats in the tool description, e.g. performed_on: \"2025-01-31\", limit: 20."},
}

// fail turns a store error into text the agent can act on; anything
// unexpected is logged and stays generic.
func (t *tools) fail(ctx context.Context, userID int64, exercise string, err error) error {
	if errors.Is(err, apperr.ErrExerciseNotFound) {
		return t.unknownExercise(ctx, userID, exercise)
	}
	for _, known := range knownErrors {
		if errors.Is(err, known.err) {
			return errors.New(known.msg)
		}
	}
	log.Error().Err(err).Msg("mcp tool failed")
	return errors.New(msgInternal)
}

// unknownExercise names the closest existing exercises, aliases included,
// since a filter accepts either.
func (t *tools) unknownExercise(ctx context.Context, userID int64, name string) error {
	exercises, err := t.store.ListExercises(ctx, userID)
	if err != nil {
		log.Error().Err(err).Msg("mcp exercise suggestions failed")
		return fmt.Errorf("Exercise %q not found: call list_exercises to see the exact names and aliases, then retry with one of them.", name)
	}
	var candidates []string
	for _, ex := range exercises {
		candidates = append(candidates, ex.Name)
		candidates = append(candidates, ex.Aliases...)
	}

	closest := similarity.Rank(name, candidates, maxSuggestions)
	if len(closest) == 0 {
		return fmt.Errorf("Exercise %q not found and no similar names exist: call list_exercises to see the exact names and aliases, then retry with one of them.", name)
	}
	names := make([]string, len(closest))
	for i, m := range closest {
		names[i] = fmt.Sprintf("%q", m.Name)
	}
	return fmt.Errorf("Exercise %q not found. Closest existing exercises: %s. Retry with one of them, or call list_exercises to see all names.", name, strings.Join(names, ", "))
}

type fieldHint struct {
	rule    string
	example string
}

var fieldHints = map[string]fieldHint{
	"from":                {"must be a date in YYYY-MM-DD form", `from: "2025-01-31"`},
	"to":                  {"must be a date in YYYY-MM-DD form", `to: "2025-01-31"`},
	"performed_on":        {"is required and must be a date in YYYY-MM-DD form", `performed_on: "2025-01-31"`},
	"type":                {"must be one of: " + strings.Join(workout.Types, ", "), `type: "push"`},
	"limit":               {fmt.Sprintf("must be a whole number from 1 to %d", maxListLimit), "limit: 20"},
	"name":                {fmt.Sprintf("must be at most %d characters", apiclient.MaxNameCharacters), `name: "Push day"`},
	"kcal":                {"must be a whole number, 0 or more", "kcal: 450"},
	"protein_g":           {"must be a whole number, 0 or more", "protein_g: 120"},
	"raw_text":            {"is required: the workout as free text", `raw_text: "Bench press 80x5, 80x5, 75x6"`},
	"started_at":          {"and finished_at must be given together, finished_at not before started_at", `started_at: "2025-01-31T18:00:00Z", finished_at: "2025-01-31T19:15:00Z"`},
	"finished_at":         {"and started_at must be given together, finished_at not before started_at", `started_at: "2025-01-31T18:00:00Z", finished_at: "2025-01-31T19:15:00Z"`},
	"entries.name":        {"is required: the exercise name", `name: "Bench press"`},
	"entries.sets.weight": {`is required: kg as a decimal string with at most 4 integer and 2 fractional digits, "0" for bodyweight`, `weight: "62.5"`},
	"entries.sets.reps":   {"must be a whole number, 1 or more", "reps: 8"},
	"bad_name":            {"is required: the misspelled exercise name", `bad_name: "Bench pres"`},
	"correct_name":        {"is required: the existing exercise name", `correct_name: "Bench press"`},
	"workout_id":          {"must be a workout id from search_workouts", "workout_id: 123"},
	"program_id":          {"must be a program id from list_programs", `program_id: "0b9f6c0e-5d4a-4f6e-9a57-2f1d3c1d9e11"`},
	"expected_updated_at": {"is required: the program's updated_at exactly as list_programs returned it", `expected_updated_at: "2025-01-31T18:00:00Z"`},
}

var indexPattern = regexp.MustCompile(`\[\d+\]`)

// invalid names every field that failed validation with its rule and a correct example.
func invalid(err error) error {
	var failures validator.ValidationErrors
	if !errors.As(err, &failures) {
		return errors.New(msgInternal)
	}
	messages := make([]string, 0, len(failures))
	for _, f := range failures {
		if f.Tag() == apiclient.TagFromAfterTo {
			messages = append(messages, msgFromAfterTo)
			continue
		}
		display, key := fieldPath(f.Namespace())
		hint, ok := fieldHints[key]
		if !ok {
			messages = append(messages, fmt.Sprintf("%s is invalid (rule %q)", display, f.Tag()))
			continue
		}
		messages = append(messages, fmt.Sprintf("%s %s, e.g. %s", display, hint.rule, hint.example))
	}
	return errors.New("Invalid input: " + strings.Join(messages, "; "))
}

// fieldPath turns "SaveWorkoutRequest.Entries[0].Sets[1].Weight" into the
// display path "entries[0].sets[1].weight" and the lookup key "entries.sets.weight".
func fieldPath(namespace string) (display, key string) {
	_, path, _ := strings.Cut(namespace, ".")
	segments := strings.Split(path, ".")
	keys := make([]string, len(segments))
	displays := make([]string, len(segments))
	for i, segment := range segments {
		name := snake(indexPattern.ReplaceAllString(segment, ""))
		keys[i] = name
		displays[i] = name + indexPattern.FindString(segment)
	}
	return strings.Join(displays, "."), strings.Join(keys, ".")
}

func snake(name string) string {
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 && !unicode.IsUpper(runes[i-1]) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func programRulesError() error {
	return fmt.Errorf(msgProgramRules,
		apiclient.MaxNameCharacters, apiclient.MaxProgramExercises, apiclient.MaxNameCharacters,
		apiclient.MaxProgramSets, apiclient.MaxProgramTargetReps)
}
