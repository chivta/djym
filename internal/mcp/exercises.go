package mcp

import (
	"context"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
	"gymbro/internal/workout"
)

type exerciseOutput struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases"`
}

type listExercisesOutput struct {
	Exercises []exerciseOutput `json:"exercises"`
}

func (t *tools) listExercises(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, listExercisesOutput, error) {
	userID := currentUser(ctx)
	exercises, err := t.store.ListExercises(ctx, userID)
	if err != nil {
		return nil, listExercisesOutput{}, t.fail(ctx, userID, "", err)
	}
	return nil, listExercisesOutput{Exercises: toExerciseOutputs(exercises)}, nil
}

func toExerciseOutputs(exercises []apiclient.Exercise) []exerciseOutput {
	out := make([]exerciseOutput, len(exercises))
	for i, ex := range exercises {
		aliases := slices.Clone(ex.Aliases)
		if aliases == nil {
			aliases = []string{}
		}
		slices.SortFunc(aliases, compareNames)
		out[i] = exerciseOutput{Name: ex.Name, Aliases: aliases}
	}
	slices.SortFunc(out, func(a, b exerciseOutput) int { return compareNames(a.Name, b.Name) })
	return out
}

func compareNames(a, b string) int { return strings.Compare(workout.NameKey(a), workout.NameKey(b)) }

type replaceExerciseInput struct {
	BadName     string `json:"bad_name"     jsonschema:"the misspelled or duplicate exercise name, e.g. \"Bench pres\""`
	CorrectName string `json:"correct_name" jsonschema:"an existing exercise name or alias to keep, e.g. \"Bench press\""`
}

type replaceExerciseOutput struct {
	Outcome  string         `json:"outcome"`
	Exercise exerciseOutput `json:"exercise"`
}

func (t *tools) replaceExercise(ctx context.Context, _ *sdk.CallToolRequest, in replaceExerciseInput) (*sdk.CallToolResult, replaceExerciseOutput, error) {
	userID := currentUser(ctx)
	req := apiclient.ReplaceExerciseRequest{BadName: t.trimName(in.BadName), CorrectName: t.trimName(in.CorrectName)}
	err := t.validate.Struct(req)
	if err != nil {
		return nil, replaceExerciseOutput{}, invalid(err)
	}

	resp, err := t.store.ReplaceExercise(ctx, userID, req.BadName, req.CorrectName)
	if err != nil {
		return nil, replaceExerciseOutput{}, t.fail(ctx, userID, req.CorrectName, err)
	}
	return nil, replaceExerciseOutput{Outcome: resp.Outcome, Exercise: toExerciseOutputs([]apiclient.Exercise{resp.Exercise})[0]}, nil
}
