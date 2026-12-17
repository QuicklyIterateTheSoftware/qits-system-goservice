// Package upstream provides the cutover proxy to legacy Java qits-system
// (qits-4040). When the `system-go` toggle is false, both REST HTTP requests
// and WebSocket upgrades (/system/targets/socket, /system/api/terminals/{id})
// are forwarded transparently to QITS_SYSTEM_JAVA_ORIGIN so cutover can be
// tested and rolled back instantaneously without downtime.
package upstream

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// ToggleReader abstracts qits-integrations-golib/toggles.Client.
type ToggleReader interface {
	BoolOr(ctx context.Context, slug string, fallback bool) bool
}

// Proxy forwards HTTP and WebSocket requests to the legacy Java qits-system origin.
type Proxy struct {
	origin       *url.URL
	reverse      *httputil.ReverseProxy
	toggles      ToggleReader
	toggleSlug   string
	defaultUseGo bool
	log          *slog.Logger
}

// New constructs a Proxy for origin (empty disables proxying).
func New(origin string, toggles ToggleReader, toggleSlug string, defaultUseGo bool, log *slog.Logger) (*Proxy, error) {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		return nil, nil
	}
	u, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	// Use an explicit HTTP/1.1 transport so WebSocket (HTTP 101 Switching Protocols)
	// upgrades pass cleanly through ReverseProxy without HTTP/2 negotiation issues.
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			// Preserve WebSocket upgrade headers explicitly when present.
			if isWebSocketUpgrade(pr.In) {
				pr.Out.Header.Set("Connection", "Upgrade")
				pr.Out.Header.Set("Upgrade", pr.In.Header.Get("Upgrade"))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Warn("upstream java qits-system proxy failed",
				"method", r.Method, "path", r.URL.Path, "error", err)
			http.Error(w, "upstream system service unreachable", http.StatusBadGateway)
		},
	}
	return &Proxy{
		origin:       u,
		reverse:      rp,
		toggles:      toggles,
		toggleSlug:   strings.TrimSpace(toggleSlug),
		defaultUseGo: defaultUseGo,
		log:          log,
	}, nil
}

func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

// Enabled reports whether a legacy Java origin is configured.
func (p *Proxy) Enabled() bool {
	return p != nil && p.reverse != nil
}

// UseGo reports whether Go should handle traffic & background work rather than
// proxying to legacy Java. When no proxy is configured, Go always handles it.
func (p *Proxy) UseGo(ctx context.Context) bool {
	if !p.Enabled() {
		return true
	}
	if p.toggleSlug == "" || p.toggles == nil {
		return p.defaultUseGo
	}
	return p.toggles.BoolOr(ctx, p.toggleSlug, p.defaultUseGo)
}

// Forward proxies r (HTTP or WebSocket upgrade) to the legacy Java service.
func (p *Proxy) Forward(w http.ResponseWriter, r *http.Request) {
	if !p.Enabled() {
		http.Error(w, "not implemented", http.StatusNotImplemented)
		return
	}
	p.reverse.ServeHTTP(w, r)
}

// Gate wraps a Go handler so that when UseGo(ctx) is false, requests proxy
// transparently to legacy Java instead.
func (p *Proxy) Gate(goHandler http.Handler) http.Handler {
	if !p.Enabled() {
		return goHandler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.UseGo(r.Context()) {
			goHandler.ServeHTTP(w, r)
			return
		}
		p.Forward(w, r)
	})
}
