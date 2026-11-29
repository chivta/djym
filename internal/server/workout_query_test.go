package server

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"

	"gymbro/internal/apiclient"
)

type listStoreFake struct {
	mobileStoreFake
	query apiclient.ListWorkoutsQuery
}

func (f *listStoreFake) ListWorkouts(_ context.Context, _ int64, q apiclient.ListWorkoutsQuery) (apiclient.ListWorkoutsResponse, error) {
	f.calls++
	f.query = q
	return apiclient.ListWorkoutsResponse{Workouts: []apiclient.Workout{}}, nil
}

func listRouter(t *testing.T, f *listStoreFake) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	v, err := newValidator()
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(authenticate("bot-secret", f))
	h := handlers{store: f, validate: v}
	v1 := r.Group("/v1")
	h.register(v1.Group("", requireService()), v1.Group("", requireUserAccess()))
	return r
}

func TestListWorkoutsQueryValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		query  url.Values
		status int
		want   apiclient.ListWorkoutsQuery
	}{
		{name: "defaults", query: url.Values{}, status: http.StatusOK, want: apiclient.ListWorkoutsQuery{Limit: 20}},
		{name: "all filters", query: url.Values{"limit": {"5"}, "before": {"abc"}, "from": {"2026-01-01"}, "to": {"2026-02-01"}, "type": {"PUSH"}, "exercise": {"  Bench  press "}},
			status: http.StatusOK, want: apiclient.ListWorkoutsQuery{Limit: 5, Before: "abc", From: "2026-01-01", To: "2026-02-01", Type: "PUSH", Exercise: "Bench  press"}},
		{name: "equal bounds", query: url.Values{"from": {"2026-01-01"}, "to": {"2026-01-01"}}, status: http.StatusOK, want: apiclient.ListWorkoutsQuery{Limit: 20, From: "2026-01-01", To: "2026-01-01"}},
		{name: "malformed from", query: url.Values{"from": {"01.01.2026"}}, status: http.StatusBadRequest},
		{name: "impossible to", query: url.Values{"to": {"2026-02-30"}}, status: http.StatusBadRequest},
		{name: "from after to", query: url.Values{"from": {"2026-02-01"}, "to": {"2026-01-01"}}, status: http.StatusBadRequest},
		{name: "bad type", query: url.Values{"type": {"cardio"}}, status: http.StatusBadRequest},
		{name: "bad limit", query: url.Values{"limit": {"101"}}, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &listStoreFake{}
			w := request(listRouter(t, f), "GET", "/v1/users/1/workouts?"+tc.query.Encode(), "", "Bearer bot-secret", "", "", "")
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status == http.StatusOK && f.query != tc.want {
				t.Fatalf("query %+v, want %+v", f.query, tc.want)
			}
			if tc.status != http.StatusOK && f.calls != 0 {
				t.Fatal("store called")
			}
		})
	}
}
