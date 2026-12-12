// Package mcp serves the caller's training history to AI agents over MCP.
// Every tool calls the store as the authenticated user; the caller is whoever
// owns the bearer session, never a tool argument.
package mcp

import (
	"context"
	"net/http"
	"time"

	"github.com/go-playground/validator/v10"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gymbro/internal/apiclient"
	"gymbro/internal/metrics"
)

const (
	serverName    = "djym"
	serverVersion = "1.0.0"

	methodCallTool = "tools/call"
)

// Store is what the tools need from the database; the API store implements it.
type Store interface {
	ListWorkouts(ctx context.Context, userID int64, q apiclient.ListWorkoutsQuery) (apiclient.ListWorkoutsResponse, error)
	CreateWorkout(ctx context.Context, userID int64, req apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error)
	UpdateWorkout(ctx context.Context, userID, workoutID int64, req apiclient.UpdateWorkoutRequest) (apiclient.SaveWorkoutResponse, error)
	DeleteWorkout(ctx context.Context, userID, workoutID int64) error
	ListPrograms(ctx context.Context, userID int64) (apiclient.ListProgramsResponse, error)
	CreateProgram(ctx context.Context, userID int64, req apiclient.CreateProgramRequest) (apiclient.Program, bool, error)
	UpdateProgram(ctx context.Context, userID int64, id string, req apiclient.UpdateProgramRequest) (apiclient.Program, error)
	DeleteProgram(ctx context.Context, userID int64, id string, expected time.Time) error
	ListExercises(ctx context.Context, userID int64) ([]apiclient.Exercise, error)
	ReplaceExercise(ctx context.Context, userID int64, badName, correctName string) (apiclient.ReplaceExerciseResponse, error)
}

// Deps is the wiring surface. The input rules are the REST handlers' own, so
// the server passes them in rather than this package restating them.
type Deps struct {
	Store            Store
	Validate         *validator.Validate
	TrimName         func(string) string
	NormalizeProgram func(name *string, entries []apiclient.ProgramEntry) bool
}

type userKey struct{}

// WithUser carries the authenticated user id into the tool handlers. It is the
// only way a tool learns who is calling.
func WithUser(ctx context.Context, userID int64) context.Context {
	return context.WithValue(ctx, userKey{}, userID)
}

func currentUser(ctx context.Context) int64 {
	id, _ := ctx.Value(userKey{}).(int64)
	return id
}

type tools struct {
	store            Store
	validate         *validator.Validate
	trimName         func(string) string
	normalizeProgram func(name *string, entries []apiclient.ProgramEntry) bool
}

func newServer(d Deps) *sdk.Server {
	t := &tools{store: d.Store, validate: d.Validate, trimName: d.TrimName, normalizeProgram: d.NormalizeProgram}
	srv := sdk.NewServer(&sdk.Implementation{Name: serverName, Version: serverVersion}, nil)
	t.register(srv)
	srv.AddReceivingMiddleware(observeToolCalls)
	return srv
}

// observeToolCalls is the one place every tool call passes through. A tool
// failure is a result with IsError set, not a Go error.
func observeToolCalls(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		call, ok := req.(*sdk.CallToolRequest)
		if method != methodCallTool || !ok {
			return next(ctx, method, req)
		}
		start := time.Now()
		res, err := next(ctx, method, req)
		result, _ := res.(*sdk.CallToolResult)
		metrics.ObserveMCPTool(call.Params.Name, start, err != nil || (result != nil && result.IsError))
		return res, err
	}
}

// NewHandler returns the MCP endpoint. It is stateless: the API runs without
// session affinity and has nothing to resume, so every request stands alone.
// Authentication is the caller's job and must run first.
func NewHandler(d Deps) http.Handler {
	srv := newServer(d)
	return sdk.NewStreamableHTTPHandler(
		func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{Stateless: true},
	)
}
