package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// IsBackendPath reports whether a request path belongs to the Go backend API
// or health endpoint rather than the proxied web frontend.
func IsBackendPath(path string) bool {
	return path == "/health" || path == "/api" || strings.HasPrefix(path, "/api/")
}

// WrapWebUpstream wraps apiHandler behind a single-port front dispatcher when
// upstreamRaw is non-empty. Requests matching IsBackendPath (/health, /api/*)
// go directly to apiHandler with zero proxy overhead; all other requests are
// transparently reverse-proxied to the internal web server (e.g. Next.js on
// http://127.0.0.1:3001) without passing through API-specific middleware.
func WrapWebUpstream(apiHandler http.Handler, upstreamRaw string) (http.Handler, error) {
	if apiHandler == nil {
		return nil, fmt.Errorf("api handler is required")
	}
	trimmed := strings.TrimSpace(upstreamRaw)
	if trimmed == "" {
		return apiHandler, nil
	}
	target, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid WEB_UPSTREAM_URL %q: %w", trimmed, err)
	}
	if (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return nil, fmt.Errorf("WEB_UPSTREAM_URL must be an http or https URL with host: %q", trimmed)
	}
	if target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return nil, fmt.Errorf("WEB_UPSTREAM_URL must not include credentials, query, or fragment: %q", trimmed)
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// Preserve the browser's Host header so Next.js redirects and CSP
			// compute the true public origin instead of the loopback upstream.
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			if proto := strings.ToLower(strings.TrimSpace(pr.In.Header.Get("X-Forwarded-Proto"))); proto == "http" || proto == "https" {
				pr.Out.Header.Set("X-Forwarded-Proto", proto)
			}
			if fwdHost := strings.TrimSpace(pr.In.Header.Get("X-Forwarded-Host")); fwdHost != "" {
				pr.Out.Header.Set("X-Forwarded-Host", fwdHost)
			}
		},
		Transport: &http.Transport{
			// Never route local web-upstream traffic through environment HTTP_PROXY.
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   100,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: DefaultRequestTimeout,
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			http.Error(w, "web frontend temporarily unavailable", http.StatusBadGateway)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r != nil && IsBackendPath(r.URL.Path) {
			apiHandler.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}
