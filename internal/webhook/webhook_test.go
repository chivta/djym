package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gymbro/internal/apiclient"
)

const testSecret = "test-secret"

type fakeInner struct{ err error }

func (f fakeInner) CreateWorkout(context.Context, int64, apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error) {
	return apiclient.SaveWorkoutResponse{WorkoutID: 42, Created: true}, f.err
}

type received struct {
	body      string
	timestamp string
	signature string
}

func newReceiver(t *testing.T) (*httptest.Server, chan received) {
	t.Helper()
	got := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- received{string(body), r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderSignatureV2)}
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func TestCreateWorkoutSendsSignedWebhook(t *testing.T) {
	srv, got := newReceiver(t)
	s := &Store{inner: fakeInner{}, url: srv.URL, secret: testSecret, client: srv.Client()}
	if _, err := s.CreateWorkout(context.Background(), 7, apiclient.SaveWorkoutRequest{}); err != nil {
		t.Fatal(err)
	}

	select {
	case r := <-got:
		const wantBody = `{"event":"workout.created","workout_id":42,"user_id":7}`
		if r.body != wantBody {
			t.Fatalf("body = %s", r.body)
		}
		mac := hmac.New(sha256.New, []byte(testSecret))
		mac.Write([]byte(r.timestamp + "." + r.body))
		if want := hex.EncodeToString(mac.Sum(nil)); r.signature != want {
			t.Fatalf("signature = %s, want %s", r.signature, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no webhook received")
	}
}

func TestCreateWorkoutFailureSendsNothing(t *testing.T) {
	srv, got := newReceiver(t)
	s := &Store{inner: fakeInner{err: errors.New("boom")}, url: srv.URL, secret: testSecret, client: srv.Client()}
	if _, err := s.CreateWorkout(context.Background(), 7, apiclient.SaveWorkoutRequest{}); err == nil {
		t.Fatal("want error")
	}

	select {
	case r := <-got:
		t.Fatalf("unexpected webhook %v", r)
	case <-time.After(200 * time.Millisecond):
	}
}
