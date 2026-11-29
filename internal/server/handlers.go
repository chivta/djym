package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"

	"gymbro/internal/apiclient"
	"gymbro/internal/apperr"
	"gymbro/internal/store"
)

// handlers holds the HTTP handlers. Route-group guards enforce authorization;
// saveWorkout also restricts source identity for user creates (see auth.go).
type handlers struct {
	store    handlerStore
	validate *validator.Validate
	// botUsername builds the sign-in deep link, without the @.
	botUsername string
	// cookieSecure sets the Secure attribute on auth cookies (false only for local HTTP).
	cookieSecure bool
	// mcpPassword is the password of the OAuth sign-in form for MCP clients.
	mcpPassword string
	// allowedTelegramUserID is the Telegram identity MCP access tokens act as.
	allowedTelegramUserID int64
}

// handlerStore is the HTTP consumer boundary; Store implements it directly.
type handlerStore interface {
	CreateLoginRequest(context.Context, time.Duration) (store.LoginRequest, error)
	ClaimLogin(context.Context, string, time.Duration) (*store.Session, error)
	ResolveIdentity(context.Context, string, string) (int64, error)
	ConfirmLogin(context.Context, string, int64) error
	DeleteSession(context.Context, string) error
	ListPrograms(context.Context, int64) (apiclient.ListProgramsResponse, error)
	CreateProgram(context.Context, int64, apiclient.CreateProgramRequest) (apiclient.Program, bool, error)
	UpdateProgram(context.Context, int64, string, apiclient.UpdateProgramRequest) (apiclient.Program, error)
	DeleteProgram(context.Context, int64, string, time.Time) error
	CreateWorkout(context.Context, int64, apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error)
	UpdateWorkout(context.Context, int64, int64, apiclient.UpdateWorkoutRequest) (apiclient.SaveWorkoutResponse, error)
	DeleteWorkout(context.Context, int64, int64) error
	ListWorkouts(context.Context, int64, apiclient.ListWorkoutsQuery) (apiclient.ListWorkoutsResponse, error)
	ListExercises(context.Context, int64) ([]apiclient.Exercise, error)
	ReplaceExercise(context.Context, int64, string, string) (apiclient.ReplaceExerciseResponse, error)
	RegisterOAuthClient(context.Context, string, []string) (store.OAuthClient, error)
	OAuthClient(context.Context, string) (store.OAuthClient, error)
	CreateOAuthCode(context.Context, store.OAuthGrant, time.Duration) (string, error)
	ConsumeOAuthCode(context.Context, string) (store.OAuthGrant, error)
	IssueOAuthTokens(context.Context, int64, string, time.Duration, time.Duration) (store.OAuthTokens, error)
	RotateOAuthRefreshToken(context.Context, string, string, time.Duration, time.Duration) (store.OAuthTokens, error)
}

type userURI struct {
	ID int64 `uri:"id" validate:"required,gt=0"`
}

// register mounts the /v1 routes. service admits only the bot; userAccess
// admits the bot or a session of the :id user.
func (h *handlers) register(service, userAccess *gin.RouterGroup) {
	service.POST("/identities/resolve", h.resolveIdentity)
	writes := userAccess.Group("", requireWorkoutWrite())
	writes.POST("/users/:id/workouts", h.saveWorkout)
	writes.PUT("/users/:id/workouts/:workout_id", h.updateWorkout)
	writes.DELETE("/users/:id/workouts/:workout_id", h.deleteWorkout)
	userAccess.GET("/users/:id/programs", h.listPrograms)
	writes.POST("/users/:id/programs", h.createProgram)
	writes.PUT("/users/:id/programs/:program_id", h.updateProgram)
	writes.DELETE("/users/:id/programs/:program_id", h.deleteProgram)
	userAccess.GET("/users/:id/exercises", h.listExercises)
	service.POST("/users/:id/exercises/replace", h.replaceExercise)
	service.POST("/auth/telegram/confirm", h.confirmTelegram)
	userAccess.GET("/users/:id/workouts", h.listWorkouts)
}

func (h *handlers) resolveIdentity(c *gin.Context) {
	var req apiclient.ResolveIdentityRequest
	if !h.bindJSON(c, &req) || !h.valid(c, req) {
		return
	}

	userID, err := h.store.ResolveIdentity(c.Request.Context(), req.Provider, req.ExternalID)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusOK, apiclient.ResolveIdentityResponse{UserID: userID})
}

// saveWorkout always creates a new workout and answers 201.
func (h *handlers) saveWorkout(c *gin.Context) {
	userID, ok := h.bindUser(c)
	if !ok {
		return
	}
	var req apiclient.SaveWorkoutRequest
	if !h.bindJSON(c, &req) {
		return
	}
	if req.Name != nil {
		name := trimName(*req.Name)
		req.Name = &name
	}
	for i := range req.Entries {
		req.Entries[i].Name = trimName(req.Entries[i].Name)
	}
	if !h.valid(c, req) {
		return
	}

	if !currentPrincipal(c).service && (req.Source != "mobile" || h.validate.Var(req.SourceRef, "uuid") != nil) {
		respondWithError(c, apperr.ErrInvalidRequest)
		return
	}

	resp, err := h.store.CreateWorkout(c.Request.Context(), userID, req)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp)
}

// listWorkouts serves one keyset page of workouts, newest first. Limit defaults
// to 20 and is bounded to 1..100, before is an opaque cursor checked by the
// store, from and to must not be reversed.
func (h *handlers) listWorkouts(c *gin.Context) {
	userID, ok := h.bindUser(c)
	if !ok {
		return
	}
	var q apiclient.ListWorkoutsQuery
	err := c.ShouldBindQuery(&q)
	if err != nil {
		respondWithError(c, fmt.Errorf("bind query: %v: %w", err, apperr.ErrInvalidRequest))
		return
	}
	q.Exercise = trimName(q.Exercise)
	if !h.valid(c, q) {
		return
	}
	if q.From != "" && q.To != "" && q.From > q.To {
		respondWithError(c, fmt.Errorf("from after to: %w", apperr.ErrInvalidRequest))
		return
	}

	resp, err := h.store.ListWorkouts(c.Request.Context(), userID, q)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (h *handlers) listExercises(c *gin.Context) {
	userID, ok := h.bindUser(c)
	if !ok {
		return
	}

	exercises, err := h.store.ListExercises(c.Request.Context(), userID)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusOK, apiclient.ListExercisesResponse{Exercises: exercises})
}

func (h *handlers) replaceExercise(c *gin.Context) {
	userID, ok := h.bindUser(c)
	if !ok {
		return
	}
	var req apiclient.ReplaceExerciseRequest
	if !h.bindJSON(c, &req) {
		return
	}
	req.BadName = trimName(req.BadName)
	req.CorrectName = trimName(req.CorrectName)
	if !h.valid(c, req) {
		return
	}

	resp, err := h.store.ReplaceExercise(c.Request.Context(), userID, req.BadName, req.CorrectName)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// bindUser reads and validates the :id path parameter, answering 400 on failure.
func (h *handlers) bindUser(c *gin.Context) (int64, bool) {
	var uri userURI
	err := c.ShouldBindUri(&uri)
	if err != nil {
		respondWithError(c, fmt.Errorf("bind uri: %v: %w", err, apperr.ErrInvalidRequest))
		return 0, false
	}
	if !h.valid(c, uri) {
		return 0, false
	}
	return uri.ID, true
}

// bindJSON decodes the body, answering 400 on malformed JSON. Callers validate
// afterwards with valid, once any normalization is done.
func (h *handlers) bindJSON(c *gin.Context, req any) bool {
	err := c.ShouldBindJSON(req)
	if err != nil {
		respondWithError(c, fmt.Errorf("bind json: %v: %w", err, apperr.ErrInvalidRequest))
		return false
	}
	return true
}

// valid runs struct validation and answers 400 on failure.
func (h *handlers) valid(c *gin.Context, req any) bool {
	err := h.validate.Struct(req)
	if err != nil {
		respondWithError(c, fmt.Errorf("validate: %v: %w", err, apperr.ErrInvalidRequest))
		return false
	}
	return true
}

type workoutURI struct {
	ID        int64 `uri:"id" validate:"required,gt=0"`
	WorkoutID int64 `uri:"workout_id" validate:"required,gt=0"`
}

func (h *handlers) bindWorkout(c *gin.Context) (workoutURI, bool) {
	var uri workoutURI
	err := c.ShouldBindUri(&uri)
	if err != nil {
		respondWithError(c, apperr.ErrInvalidRequest)
		return uri, false
	}
	return uri, h.valid(c, uri)
}

func (h *handlers) updateWorkout(c *gin.Context) {
	uri, ok := h.bindWorkout(c)
	if !ok {
		return
	}
	var req apiclient.UpdateWorkoutRequest
	if !h.bindStrictJSON(c, &req) {
		return
	}
	if req.Name != nil {
		name := trimName(*req.Name)
		req.Name = &name
	}
	for i := range req.Entries {
		req.Entries[i].Name = trimName(req.Entries[i].Name)
	}
	if !h.valid(c, req) {
		return
	}
	resp, err := h.store.UpdateWorkout(c.Request.Context(), uri.ID, uri.WorkoutID, req)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (h *handlers) deleteWorkout(c *gin.Context) {
	uri, ok := h.bindWorkout(c)
	if !ok {
		return
	}
	err := h.store.DeleteWorkout(c.Request.Context(), uri.ID, uri.WorkoutID)
	if err != nil {
		respondWithError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Replacement endpoints reject unknown fields, especially source provenance edits.
func (h *handlers) bindStrictJSON(c *gin.Context, req any) bool {
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(req)
	if err == nil {
		var extra any
		err = decoder.Decode(&extra)
		if err == io.EOF {
			return true
		}
	}
	respondWithError(c, apperr.ErrInvalidRequest)
	return false
}
