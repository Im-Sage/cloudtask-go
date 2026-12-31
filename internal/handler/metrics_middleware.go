package handler

import (
	"time"

	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/gin-gonic/gin"
)

var metricsExcludedPaths = map[string]struct{}{
	"/healthz": {},
	"/readyz":  {},
	"/metrics": {},
}

func MetricsMiddleware(httpMetrics *metrics.HTTPMetrics) gin.HandlerFunc {
	return func(c *gin.Context) {
		if httpMetrics == nil {
			c.Next()
			return
		}
		if _, excluded := metricsExcludedPaths[c.Request.URL.Path]; excluded {
			c.Next()
			return
		}

		httpMetrics.IncInFlight()
		start := time.Now()
		defer func() {
			httpMetrics.DecInFlight()
			route := c.FullPath()
			if route == "" {
				route = metrics.RouteUnmatched
			}
			httpMetrics.ObserveRequest(c.Request.Method, route, c.Writer.Status(), time.Since(start))
		}()

		c.Next()
	}
}
