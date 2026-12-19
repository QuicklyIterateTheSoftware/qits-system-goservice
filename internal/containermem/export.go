package containermem

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"

	"qits.wohlben.eu/qits-integrations-golib/telemetry"
)

// NewExporter sends to endpoint's /v1/metrics (telemetry.Endpoint() when
// empty), with the bearer of tokens where telemetry.BearerAllowed admits it,
// as the service's own telemetry does. It answers telemetry.ErrNoEndpoint
// when there is no endpoint.
func NewExporter(ctx context.Context, endpoint string, tokens telemetry.TokenSource) (*otlpmetrichttp.Exporter, error) {
	if endpoint == "" {
		endpoint = telemetry.Endpoint()
	}
	if endpoint == "" {
		return nil, telemetry.ErrNoEndpoint
	}
	client := &http.Client{}
	if tokens != nil {
		client.Transport = bearer{tokens: tokens}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(endpoint+"/v1/metrics"),
		otlpmetrichttp.WithHTTPClient(client),
		otlpmetrichttp.WithTimeout(10*time.Second))
}

type bearer struct{ tokens telemetry.TokenSource }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if !allowed(r.URL) {
		return http.DefaultTransport.RoundTrip(r)
	}
	tok, err := b.tokens.Token(r.Context())
	if err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, fmt.Errorf("containermem: no bearer for the export: %w", err)
	}
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+tok)
	return http.DefaultTransport.RoundTrip(req)
}

func allowed(u *url.URL) bool { return telemetry.BearerAllowed(u, "", nil) }
