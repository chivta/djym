package mcp

import (
	"context"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
)

type programEntryInput struct {
	Name          string `json:"name"                      jsonschema:"exercise name, e.g. \"Bench press\""`
	SetCount      int    `json:"set_count"                 jsonschema:"number of sets, 1-100"`
	TargetReps    *int   `json:"target_reps,omitempty"     jsonschema:"target reps per set, 1-9999; not together with a range"`
	TargetRepsMin *int   `json:"target_reps_min,omitempty" jsonschema:"low end of a target rep range; give it together with target_reps_max"`
	TargetRepsMax *int   `json:"target_reps_max,omitempty" jsonschema:"high end of a target rep range; give it together with target_reps_min"`
}

type programFields struct {
	Name    string              `json:"name"    jsonschema:"program name, e.g. \"Push A\""`
	Entries []programEntryInput `json:"entries" jsonschema:"exercises in order, 1-100"`
}

func (f programFields) entries() []apiclient.ProgramEntry {
	entries := make([]apiclient.ProgramEntry, len(f.Entries))
	for i, e := range f.Entries {
		entries[i] = apiclient.ProgramEntry{Name: e.Name, SetCount: e.SetCount, TargetReps: e.TargetReps, TargetRepsMin: e.TargetRepsMin, TargetRepsMax: e.TargetRepsMax}
	}
	return entries
}

type listProgramsOutput struct {
	Programs []apiclient.Program `json:"programs"`
}

func (t *tools) listPrograms(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, listProgramsOutput, error) {
	userID := currentUser(ctx)
	resp, err := t.store.ListPrograms(ctx, userID)
	if err != nil {
		return nil, listProgramsOutput{}, t.fail(ctx, userID, "", err)
	}
	if resp.Programs == nil {
		resp.Programs = []apiclient.Program{}
	}
	return nil, listProgramsOutput{Programs: resp.Programs}, nil
}

func (t *tools) createProgram(ctx context.Context, _ *sdk.CallToolRequest, in programFields) (*sdk.CallToolResult, apiclient.Program, error) {
	userID := currentUser(ctx)
	req := apiclient.CreateProgramRequest{ID: uuid.NewString(), Name: in.Name, Entries: in.entries()}
	if !t.normalizeProgram(&req.Name, req.Entries) {
		return nil, apiclient.Program{}, programRulesError()
	}

	program, _, err := t.store.CreateProgram(ctx, userID, req)
	if err != nil {
		return nil, apiclient.Program{}, t.fail(ctx, userID, "", err)
	}
	return nil, program, nil
}

type updateProgramInput struct {
	ProgramID         string    `json:"program_id"          jsonschema:"id of the program to replace, from list_programs"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at" jsonschema:"the program's updated_at exactly as list_programs returned it"`
	programFields
}

func (t *tools) updateProgram(ctx context.Context, _ *sdk.CallToolRequest, in updateProgramInput) (*sdk.CallToolResult, apiclient.Program, error) {
	userID := currentUser(ctx)
	err := t.validate.Var(in.ProgramID, "uuid")
	if err != nil {
		return nil, apiclient.Program{}, badField(keyProgramID)
	}
	req := apiclient.UpdateProgramRequest{Name: in.Name, Entries: in.entries(), ExpectedUpdatedAt: in.ExpectedUpdatedAt}
	err = t.validate.Struct(req)
	if err != nil {
		return nil, apiclient.Program{}, invalid(err)
	}
	if !t.normalizeProgram(&req.Name, req.Entries) {
		return nil, apiclient.Program{}, programRulesError()
	}

	program, err := t.store.UpdateProgram(ctx, userID, in.ProgramID, req)
	if err != nil {
		return nil, apiclient.Program{}, t.fail(ctx, userID, "", err)
	}
	return nil, program, nil
}

type deleteProgramInput struct {
	ProgramID         string    `json:"program_id"          jsonschema:"id of the program to delete, from list_programs"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at" jsonschema:"the program's updated_at exactly as list_programs returned it"`
}

type deleteProgramOutput struct {
	Deleted   bool   `json:"deleted"`
	ProgramID string `json:"program_id"`
}

func (t *tools) deleteProgram(ctx context.Context, _ *sdk.CallToolRequest, in deleteProgramInput) (*sdk.CallToolResult, deleteProgramOutput, error) {
	userID := currentUser(ctx)
	err := t.validate.Var(in.ProgramID, "uuid")
	if err != nil {
		return nil, deleteProgramOutput{}, badField(keyProgramID)
	}
	req := apiclient.DeleteProgramRequest{ExpectedUpdatedAt: in.ExpectedUpdatedAt}
	err = t.validate.Struct(req)
	if err != nil {
		return nil, deleteProgramOutput{}, invalid(err)
	}

	err = t.store.DeleteProgram(ctx, userID, in.ProgramID, req.ExpectedUpdatedAt)
	if err != nil {
		return nil, deleteProgramOutput{}, t.fail(ctx, userID, "", err)
	}
	return nil, deleteProgramOutput{Deleted: true, ProgramID: in.ProgramID}, nil
}
