package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/rs/zerolog/log"

	"gymbro/internal/apiclient"
	"gymbro/internal/store"
)

const (
	EventWorkoutCreated = "workout.created"
	HeaderTimestamp     = "X-Webhook-Timestamp"
	HeaderSignatureV2   = "X-Webhook-Signature-V2"
	deliveryTimeout     = 10 * time.Second
)

type payload struct {
	Event     string `json:"event"`
	WorkoutID int64  `json:"workout_id"`
	UserID    int64  `json:"user_id"`
}

type creator interface {
	CreateWorkout(context.Context, int64, apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error)
}

// Store sends a signed webhook after every successful CreateWorkout.
type Store struct {
	*store.Store
	inner  creator
	url    string
	secret string
	client *http.Client
}

func NewStore(inner *store.Store, url, secret string) *Store {
	return &Store{Store: inner, inner: inner, url: url, secret: secret, client: &http.Client{}}
}

func (s *Store) CreateWorkout(ctx context.Context, userID int64, req apiclient.SaveWorkoutRequest) (apiclient.SaveWorkoutResponse, error) {
	resp, err := s.inner.CreateWorkout(ctx, userID, req)
	if err != nil {
		return resp, err
	}
	go s.send(context.WithoutCancel(ctx), payload{Event: EventWorkoutCreated, WorkoutID: resp.WorkoutID, UserID: userID})
	return resp, nil
}

func (s *Store) send(ctx context.Context, p payload) {
	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()

	err := s.post(ctx, p)
	if err != nil {
		log.Error().Err(err).Str("event", p.Event).Int64("workout_id", p.WorkoutID).Msg("webhook delivery failed")
	}
}

func (s *Store) post(ctx context.Context, p payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(s.secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderTimestamp, timestamp)
	req.Header.Set(HeaderSignatureV2, hex.EncodeToString(mac.Sum(nil)))

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}
