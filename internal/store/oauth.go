package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"gymbro/internal/token"
)

const (
	insertOAuthClient = `INSERT INTO oauth_clients (client_id, client_name, redirect_uris) VALUES ($1, $2, $3)`
	selectOAuthClient = `SELECT client_name, redirect_uris FROM oauth_clients WHERE client_id = $1`

	deleteExpiredOAuthCodes = `DELETE FROM oauth_codes WHERE expires_at <= now() OR consumed`
	insertOAuthCode         = `INSERT INTO oauth_codes (code_hash, client_id, redirect_uri, code_challenge, user_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + $6::interval)`
	consumeOAuthCode = `UPDATE oauth_codes SET consumed = true
		WHERE code_hash = $1 AND NOT consumed AND expires_at > now()
		RETURNING client_id, redirect_uri, code_challenge, user_id`

	deleteExpiredOAuthRefresh = `DELETE FROM oauth_refresh_tokens WHERE expires_at <= now()`
	insertOAuthRefresh        = `INSERT INTO oauth_refresh_tokens (token_hash, client_id, user_id, expires_at)
		VALUES ($1, $2, $3, now() + $4::interval)`
	deleteOAuthRefresh = `DELETE FROM oauth_refresh_tokens
		WHERE token_hash = $1 AND client_id = $2 AND expires_at > now()
		RETURNING user_id`
)

var (
	// ErrOAuthUnknownClient: no registered client has this id.
	ErrOAuthUnknownClient = errors.New("unknown oauth client")
	// ErrOAuthInvalidGrant: the code or refresh token is unknown, expired, used, or issued to another client.
	ErrOAuthInvalidGrant = errors.New("invalid oauth grant")
)

// OAuthClient is a dynamically registered public client.
type OAuthClient struct {
	ID           string
	Name         string
	RedirectURIs []string
}

// OAuthGrant is what an authorization code is bound to.
type OAuthGrant struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	UserID        int64
}

// OAuthTokens is the result of a token exchange: Session is the access token
// and RefreshToken the one-time credential that renews it. Only hashes are stored.
type OAuthTokens struct {
	Session      Session
	RefreshToken string
}

// RegisterOAuthClient stores a new public client under a fresh client id.
func (s *Store) RegisterOAuthClient(ctx context.Context, name string, redirectURIs []string) (OAuthClient, error) {
	client := OAuthClient{ID: token.New(), Name: name, RedirectURIs: redirectURIs}
	_, err := s.pool.Exec(ctx, insertOAuthClient, client.ID, name, redirectURIs)
	if err != nil {
		return OAuthClient{}, fmt.Errorf("insert oauth client: %w", err)
	}
	return client, nil
}

// OAuthClient returns a registered client or ErrOAuthUnknownClient.
func (s *Store) OAuthClient(ctx context.Context, id string) (OAuthClient, error) {
	client := OAuthClient{ID: id}
	err := s.pool.QueryRow(ctx, selectOAuthClient, id).Scan(&client.Name, &client.RedirectURIs)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthClient{}, ErrOAuthUnknownClient
	}
	if err != nil {
		return OAuthClient{}, fmt.Errorf("select oauth client: %w", err)
	}
	return client, nil
}

// CreateOAuthCode stores an authorization code for grant, valid for ttl, and returns it.
func (s *Store) CreateOAuthCode(ctx context.Context, grant OAuthGrant, ttl time.Duration) (string, error) {
	code := token.New()
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, deleteExpiredOAuthCodes)
		if err != nil {
			return fmt.Errorf("delete expired oauth codes: %w", err)
		}
		_, err = tx.Exec(ctx, insertOAuthCode, token.Hash(code), grant.ClientID, grant.RedirectURI, grant.CodeChallenge, grant.UserID, ttl)
		if err != nil {
			return fmt.Errorf("insert oauth code: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", mapPgError(err)
	}
	return code, nil
}

// ConsumeOAuthCode marks the code used and returns its binding. A code works
// once: an unknown, expired or already consumed one fails with ErrOAuthInvalidGrant.
func (s *Store) ConsumeOAuthCode(ctx context.Context, code string) (OAuthGrant, error) {
	var grant OAuthGrant
	err := s.pool.QueryRow(ctx, consumeOAuthCode, token.Hash(code)).
		Scan(&grant.ClientID, &grant.RedirectURI, &grant.CodeChallenge, &grant.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthGrant{}, ErrOAuthInvalidGrant
	}
	if err != nil {
		return OAuthGrant{}, fmt.Errorf("consume oauth code: %w", err)
	}
	return grant, nil
}

// IssueOAuthTokens creates a session valid for accessTTL and a refresh token
// valid for refreshTTL, both for userID.
func (s *Store) IssueOAuthTokens(ctx context.Context, userID int64, clientID string, accessTTL, refreshTTL time.Duration) (OAuthTokens, error) {
	var tokens OAuthTokens
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		tokens, err = issueOAuthTokens(ctx, tx, userID, clientID, accessTTL, refreshTTL)
		return err
	})
	if err != nil {
		return OAuthTokens{}, err
	}
	return tokens, nil
}

// RotateOAuthRefreshToken spends a refresh token of clientID and issues a new
// session and refresh token in the same transaction. An unknown, expired,
// spent or foreign refresh token fails with ErrOAuthInvalidGrant.
func (s *Store) RotateOAuthRefreshToken(ctx context.Context, refreshToken, clientID string, accessTTL, refreshTTL time.Duration) (OAuthTokens, error) {
	var tokens OAuthTokens
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var userID int64
		err := tx.QueryRow(ctx, deleteOAuthRefresh, token.Hash(refreshToken), clientID).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOAuthInvalidGrant
		}
		if err != nil {
			return fmt.Errorf("delete oauth refresh token: %w", err)
		}
		tokens, err = issueOAuthTokens(ctx, tx, userID, clientID, accessTTL, refreshTTL)
		return err
	})
	if err != nil {
		return OAuthTokens{}, err
	}
	return tokens, nil
}

func issueOAuthTokens(ctx context.Context, tx pgx.Tx, userID int64, clientID string, accessTTL, refreshTTL time.Duration) (OAuthTokens, error) {
	tokens := OAuthTokens{Session: Session{Token: token.New(), UserID: userID}, RefreshToken: token.New()}
	_, err := tx.Exec(ctx, deleteExpiredOAuthRefresh)
	if err != nil {
		return OAuthTokens{}, fmt.Errorf("delete expired oauth refresh tokens: %w", err)
	}
	err = tx.QueryRow(ctx, insertSession, token.Hash(tokens.Session.Token), userID, accessTTL).Scan(&tokens.Session.ExpiresAt)
	if err != nil {
		return OAuthTokens{}, fmt.Errorf("insert session: %w", err)
	}
	_, err = tx.Exec(ctx, insertOAuthRefresh, token.Hash(tokens.RefreshToken), clientID, userID, refreshTTL)
	if err != nil {
		return OAuthTokens{}, fmt.Errorf("insert oauth refresh token: %w", err)
	}
	return tokens, nil
}
