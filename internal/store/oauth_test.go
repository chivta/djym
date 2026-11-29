package store

import (
	"errors"
	"testing"
	"time"

	"gymbro/internal/token"
)

func TestOAuthStorePostgres(t *testing.T) {
	s, pool, ctx := localMobileStore(t)
	user := newTestUser(t, ctx, pool)

	client, err := s.RegisterOAuthClient(ctx, "Claude", []string{"https://claude.ai/callback"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, `DELETE FROM oauth_clients WHERE client_id = $1`, client.ID)
		if err != nil {
			t.Error(err)
		}
	})
	got, err := s.OAuthClient(ctx, client.ID)
	if err != nil || got.Name != "Claude" || len(got.RedirectURIs) != 1 || got.RedirectURIs[0] != "https://claude.ai/callback" {
		t.Fatalf("client = %+v, %v", got, err)
	}
	if _, err := s.OAuthClient(ctx, "unknown"); !errors.Is(err, ErrOAuthUnknownClient) {
		t.Fatalf("unknown client: %v", err)
	}

	grant := OAuthGrant{ClientID: client.ID, RedirectURI: "https://claude.ai/callback", CodeChallenge: "challenge", UserID: user}

	t.Run("code is single use", func(t *testing.T) {
		code, err := s.CreateOAuthCode(ctx, grant, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ConsumeOAuthCode(ctx, code)
		if err != nil || got != grant {
			t.Fatalf("consume = %+v, %v", got, err)
		}
		if _, err := s.ConsumeOAuthCode(ctx, code); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Fatalf("second consume: %v", err)
		}
	})

	t.Run("expired code is rejected", func(t *testing.T) {
		code, err := s.CreateOAuthCode(ctx, grant, -time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ConsumeOAuthCode(ctx, code); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Fatalf("expired consume: %v", err)
		}
	})

	t.Run("refresh rotation", func(t *testing.T) {
		first, err := s.IssueOAuthTokens(ctx, user, client.ID, time.Hour, 2*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := s.SessionUser(ctx, first.Session.Token); err != nil || id != user {
			t.Fatalf("access session = %d, %v", id, err)
		}

		if _, err := s.RotateOAuthRefreshToken(ctx, first.RefreshToken, "other-client", time.Hour, 2*time.Hour); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Fatalf("rotate for another client: %v", err)
		}
		second, err := s.RotateOAuthRefreshToken(ctx, first.RefreshToken, client.ID, time.Hour, 2*time.Hour)
		if err != nil {
			t.Fatalf("rotate: %v", err)
		}
		if second.RefreshToken == first.RefreshToken || second.Session.Token == first.Session.Token {
			t.Fatal("rotation reused a token")
		}
		if id, err := s.SessionUser(ctx, second.Session.Token); err != nil || id != user {
			t.Fatalf("rotated session = %d, %v", id, err)
		}
		if _, err := s.RotateOAuthRefreshToken(ctx, first.RefreshToken, client.ID, time.Hour, 2*time.Hour); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Fatalf("old refresh token: %v", err)
		}

		expired, err := s.IssueOAuthTokens(ctx, user, client.ID, time.Hour, -time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RotateOAuthRefreshToken(ctx, expired.RefreshToken, client.ID, time.Hour, 2*time.Hour); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Fatalf("expired refresh token: %v", err)
		}
	})

	t.Run("only hashes at rest", func(t *testing.T) {
		code, err := s.CreateOAuthCode(ctx, grant, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		tokens, err := s.IssueOAuthTokens(ctx, user, client.ID, time.Hour, 2*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct{ query, raw string }{
			{`SELECT count(*) FROM oauth_codes WHERE code_hash = $1`, code},
			{`SELECT count(*) FROM oauth_refresh_tokens WHERE token_hash = $1`, tokens.RefreshToken},
			{`SELECT count(*) FROM sessions WHERE token_hash = $1`, tokens.Session.Token},
		} {
			var raw, hashed int
			if err := pool.QueryRow(ctx, tt.query, []byte(tt.raw)).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, tt.query, token.Hash(tt.raw)).Scan(&hashed); err != nil {
				t.Fatal(err)
			}
			if raw != 0 || hashed != 1 {
				t.Fatalf("%s: raw=%d hashed=%d", tt.query, raw, hashed)
			}
		}
	})
}
