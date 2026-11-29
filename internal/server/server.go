package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"

	"gymbro/internal/apperr"
	"gymbro/internal/config"
	"gymbro/internal/database"
	"gymbro/internal/mcp"
	"gymbro/internal/store"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 15 * time.Second
	// healthPath is probed by Kubernetes; unauthenticated, 503 when the database is unreachable.
	healthPath = "/health"
	// maxMCPBodyBytes caps one MCP request body; tool inputs are small.
	maxMCPBodyBytes = 1 << 20
)

// Run wires the dependencies, serves HTTP and blocks until ctx is cancelled,
// then shuts the server down gracefully. The whole dependency graph lives here.
func Run(ctx context.Context, cfg config.Config) error {
	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer db.Close()

	validate, err := newValidator()
	if err != nil {
		return fmt.Errorf("create validator: %w", err)
	}
	st := store.New(db)
	h := &handlers{
		store:                 st,
		validate:              validate,
		botUsername:           cfg.BotUsername,
		cookieSecure:          cfg.CookieSecure,
		mcpPassword:           cfg.MCPPassword,
		allowedTelegramUserID: cfg.AllowedTelegramUserID,
	}

	router := newRouter(cfg.APISecret, st, h, func(c *gin.Context) {
		if db.Ping(c.Request.Context()) != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusOK)
	})
	srv := &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           router,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.ListenAndServe()
	}()
	log.Info().Str("addr", srv.Addr).Msg("server started")

	select {
	case err = <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	err = srv.Shutdown(shutdownCtx)
	if err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	err = <-serveErr
	if !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	log.Info().Msg("server stopped")
	return nil
}

func newRouter(secret string, sessions sessionReader, h *handlers, health gin.HandlerFunc) *gin.Engine {
	router := gin.New()
	router.Use(gin.Recovery())
	registerDocs(router)
	registerWeb(router)
	h.registerOAuth(router)
	// MCP authenticates in its own chain: the challenge header must be set before
	// authenticate can abort, so a client with an expired token learns where to sign in.
	router.Any(mcpPath, MCPChallenge(), authenticate(secret, sessions), requireBearerSession(), limitMCPBody(), h.mcpEndpoint())
	router.Use(authenticate(secret, sessions))
	router.GET(healthPath, health)
	v1 := router.Group("/v1")
	h.register(v1.Group("", requireService()), v1.Group("", requireUserAccess()))
	authGroup := router.Group("/auth")
	h.registerAuth(authGroup, authGroup.Group("", requireSession()))
	return router
}

// requireBearerSession admits only a bearer session; cookies are ambient and not accepted on /mcp.
func requireBearerSession() gin.HandlerFunc {
	return guard(func(c *gin.Context) error {
		p := currentPrincipal(c)
		if p.userID == 0 || !p.bearer {
			return apperr.ErrUnauthorized
		}
		return nil
	})
}

func limitMCPBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxMCPBodyBytes)
		c.Next()
	}
}

func (h *handlers) mcpEndpoint() gin.HandlerFunc {
	endpoint := mcp.NewHandler(mcp.Deps{Store: h.store, Validate: h.validate, TrimName: trimName, NormalizeProgram: normalizeProgram})
	return func(c *gin.Context) {
		endpoint.ServeHTTP(c.Writer, c.Request.WithContext(mcp.WithUser(c.Request.Context(), currentPrincipal(c).userID)))
	}
}
