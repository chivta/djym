// Package metrics holds the Prometheus collectors shared by the api and bot
// binaries. Collectors live on the default registry and are updated through
// package functions.
package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	OutcomeOK    = "ok"
	OutcomeError = "error"

	// unmatchedRoute labels requests no route matched, so scanners cannot mint label values.
	unmatchedRoute = "unmatched"
	// metricsPath is where Handler is mounted by both binaries.
	MetricsPath = "/metrics"
	// proxiedHeader is set by the ingress on every request it forwards; Prometheus scrapes the pod directly.
	proxiedHeader = "X-Forwarded-For"
)

var (
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
	}, []string{"method", "route", "status"})
	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route"})

	mcpToolCalls = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "mcp_tool_calls_total",
	}, []string{"tool", "outcome"})
	mcpToolDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "mcp_tool_call_duration_seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"tool"})

	botUpdates = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "bot_updates_total",
	}, []string{"handler", "outcome"})
	botUpdateDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bot_update_duration_seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"handler"})
)

// GinMiddleware records every request by its route template, never the raw path, except the skipped routes.
func GinMiddleware(skip ...string) gin.HandlerFunc {
	skipMap := make(map[string]struct{}, len(skip))
	for _, route := range skip {
		skipMap[route] = struct{}{}
	}

	return func(c *gin.Context) {
		if _, ok := skipMap[c.FullPath()]; ok {
			c.Next()
			return
		}

		start := time.Now()
		c.Next()

		route := c.FullPath()
		if route == "" {
			route = unmatchedRoute
		}
		httpRequests.WithLabelValues(c.Request.Method, route, strconv.Itoa(c.Writer.Status())).Inc()
		httpDuration.WithLabelValues(c.Request.Method, route).Observe(time.Since(start).Seconds())
	}
}

// ObserveMCPTool records one MCP tool call.
func ObserveMCPTool(tool string, start time.Time, failed bool) {
	outcome := OutcomeOK
	if failed {
		outcome = OutcomeError
	}
	mcpToolCalls.WithLabelValues(tool, outcome).Inc()
	mcpToolDuration.WithLabelValues(tool).Observe(time.Since(start).Seconds())
}

// ObserveUpdate records one handled Telegram update.
func ObserveUpdate(handler string, start time.Time, err error) {
	outcome := OutcomeOK
	if err != nil {
		outcome = OutcomeError
	}
	botUpdates.WithLabelValues(handler, outcome).Inc()
	botUpdateDuration.WithLabelValues(handler).Observe(time.Since(start).Seconds())
}

// Handler renders every registered collector in Prometheus text format.
func Handler() http.Handler { return promhttp.Handler() }

// GinHandler serves Handler to direct scrapes only: the api ingress strips
// /api and would otherwise expose /metrics, so proxied requests get 404.
func GinHandler() gin.HandlerFunc {
	h := Handler()
	return func(c *gin.Context) {
		if c.GetHeader(proxiedHeader) != "" {
			c.Status(http.StatusNotFound)
			return
		}
		h.ServeHTTP(c.Writer, c.Request)
	}
}
