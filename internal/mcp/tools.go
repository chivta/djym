package mcp

import (
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
	"gymbro/internal/workout"
)

const (
	toolSearchWorkouts   = "search_workouts"
	toolExerciseProgress = "exercise_progress"
	toolListExercises    = "list_exercises"
	toolCreateWorkout    = "create_workout"
	toolUpdateWorkout    = "update_workout"
	toolDeleteWorkout    = "delete_workout"
	toolListPrograms     = "list_programs"
	toolCreateProgram    = "create_program"
	toolUpdateProgram    = "update_program"
	toolDeleteProgram    = "delete_program"
	toolReplaceExercise  = "replace_exercise"
)

const (
	descExerciseProgress = "Show how one exercise progressed over time: one entry per workout containing it, oldest first. " +
		"exercise is required (a name or alias, see list_exercises); from and to optionally bound the dates (YYYY-MM-DD, inclusive). " +
		"Each session has date, sets ({weight, reps}, weight in kg as a decimal string), top_set (the heaviest weight, then the most reps), " +
		"volume_kg (sum of weight times reps) and best_e1rm_kg (the highest Epley estimate weight*(1+reps/30), rounded to 0.1; null when every set is bodyweight, weight 0). " +
		"Use it for strength trends and plateaus; use search_workouts to see whole workouts."

	descListExercises = "List the caller's exercises: the canonical names, each with its aliases, sorted by name. " +
		"This is the place to look for the exact names that the exercise filters of search_workouts and exercise_progress accept (an alias works as well as a name), and to spot misspelled duplicates to fix with replace_exercise."

	descCreateWorkout = "Record a new workout. performed_on (YYYY-MM-DD) and raw_text (the workout as free text) are required; entries lists the exercises in order, " +
		"each with sets of {weight, reps}: weight is kilograms as a decimal string with at most 2 decimals (\"62.5\"), \"0\" means bodyweight. " +
		"Exercise names resolve to existing exercises by name or alias; an unknown name creates a new exercise and is listed in new_exercises, so if one of them is a typo fix it with replace_exercise. " +
		"started_at and finished_at (RFC 3339) go together. Optional: name, type, note, kcal, protein_g. Returns workout_id, updated_at and new_exercises."

	descUpdateWorkout = "Replace a whole workout. Every field is overwritten: omitted optional fields (name, type, note, kcal, protein_g, started_at, finished_at) are cleared and entries become exactly the list given. " +
		"First fetch the workout with search_workouts using response_format=detailed (narrow with from/to, never with exercise: that returns only one exercise's entries and sending them back deletes the rest), change what you need, then send all fields back. " +
		"workout_id comes from search_workouts; the other fields are as in create_workout. Returns workout_id, updated_at and new_exercises."

	descDeleteWorkout = "Permanently delete one workout with its entries and sets. workout_id comes from search_workouts. Returns deleted and the workout_id."

	descListPrograms = "List the caller's workout programs (templates of exercises with set counts and rep targets), sorted by name. " +
		"Each has id, name, entries and updated_at; pass id and updated_at back to update_program or delete_program."

	descUpdateProgram = "Replace a whole program: name and entries are overwritten with what you send, in the same shape as create_program. " +
		"program_id and expected_updated_at come from list_programs; if the program changed since, the call fails and you should call list_programs again. Returns the updated program."

	descDeleteProgram = "Permanently delete a program. program_id and expected_updated_at come from list_programs; if the program changed since, the call fails and you should call list_programs again. Returns deleted and the program_id."

	descReplaceExercise = "Fix a misspelled or duplicate exercise name across the whole history. bad_name becomes an alias of correct_name (an existing exercise name or alias) and everything logged under bad_name is moved to it. " +
		"Outcome merged: bad_name was an exercise of its own and has been merged into correct_name, so all its workout entries now belong to correct_name. " +
		"Outcome alias_only: bad_name was not an exercise, so only the alias was recorded and future workouts written with it resolve to correct_name. " +
		"This rewrites history and cannot be undone. Returns the outcome and the resulting exercise with its aliases."
)

var descCreateProgram = fmt.Sprintf("Create a workout program. name is 1-%d characters; entries is 1-%d exercises in order, each with name, set_count (1-%d) and optionally either target_reps or both target_reps_min and target_reps_max (1-%d). "+
	"Returns the program with its id and updated_at.",
	apiclient.MaxNameCharacters, apiclient.MaxProgramExercises, apiclient.MaxProgramSets, apiclient.MaxProgramTargetReps)

var descSearchWorkouts = fmt.Sprintf("Search the caller's workout history, newest first. Use it for any question about past training: a date range, a workout type or one exercise over time "+
	"(for per-session strength trends prefer exercise_progress). All inputs are optional and combine. "+
	"from and to are inclusive dates (YYYY-MM-DD); type is one of: %s; exercise is an exercise name or alias (see list_exercises), and then only workouts containing it are returned, each with only that exercise's entries. "+
	"Weights are kilograms as decimal strings; weight \"0\" means bodyweight. limit is 1-%d (default %d); when has_more is true pass next_cursor as cursor to get the next older page. "+
	"response_format: concise (default) returns per workout id, date, name, type, note, kcal, protein_g, started_at, finished_at and entries as {exercise, sets:[{weight, reps}]}; "+
	"detailed adds raw_text, source, source_ref, updated_at and per entry name_as_written and position, which you need before update_workout (fetched without exercise, so every entry is there).",
	strings.Join(workout.Types, ", "), maxListLimit, defaultListLimit)

func (t *tools) register(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: toolSearchWorkouts, Description: descSearchWorkouts, Annotations: readOnly(), InputSchema: searchWorkoutsSchema()}, t.searchWorkouts)
	sdk.AddTool(s, &sdk.Tool{Name: toolExerciseProgress, Description: descExerciseProgress, Annotations: readOnly()}, t.exerciseProgress)
	sdk.AddTool(s, &sdk.Tool{Name: toolListExercises, Description: descListExercises, Annotations: readOnly()}, t.listExercises)
	sdk.AddTool(s, &sdk.Tool{Name: toolCreateWorkout, Description: descCreateWorkout}, t.createWorkout)
	sdk.AddTool(s, &sdk.Tool{Name: toolUpdateWorkout, Description: descUpdateWorkout}, t.updateWorkout)
	sdk.AddTool(s, &sdk.Tool{Name: toolDeleteWorkout, Description: descDeleteWorkout, Annotations: destructive()}, t.deleteWorkout)
	sdk.AddTool(s, &sdk.Tool{Name: toolListPrograms, Description: descListPrograms, Annotations: readOnly()}, t.listPrograms)
	sdk.AddTool(s, &sdk.Tool{Name: toolCreateProgram, Description: descCreateProgram}, t.createProgram)
	sdk.AddTool(s, &sdk.Tool{Name: toolUpdateProgram, Description: descUpdateProgram}, t.updateProgram)
	sdk.AddTool(s, &sdk.Tool{Name: toolDeleteProgram, Description: descDeleteProgram, Annotations: destructive()}, t.deleteProgram)
	sdk.AddTool(s, &sdk.Tool{Name: toolReplaceExercise, Description: descReplaceExercise}, t.replaceExercise)
}

func readOnly() *sdk.ToolAnnotations { return &sdk.ToolAnnotations{ReadOnlyHint: true} }

func destructive() *sdk.ToolAnnotations {
	yes := true
	return &sdk.ToolAnnotations{DestructiveHint: &yes}
}

// searchWorkoutsSchema is the inferred input schema with response_format
// narrowed to its two values, which struct tags cannot express.
func searchWorkoutsSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[searchWorkoutsInput](nil)
	if err != nil {
		panic(fmt.Sprintf("search_workouts schema: %v", err))
	}
	schema.Properties["response_format"].Enum = []any{formatConcise, formatDetailed}
	return schema
}
