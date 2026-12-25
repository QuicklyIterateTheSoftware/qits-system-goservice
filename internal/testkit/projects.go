package testkit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Projects is a fake qits-projects: GET /projects/api/projects/{id} answers the slug of a project
// Add told it of, else 404. The events name a lease's project by that slug, as in production.
type Projects struct {
	URL string

	mu    sync.Mutex
	slugs map[string]string
}

// NewProjects starts a fake qits-projects, with no project, for the duration of t.
func NewProjects(t testing.TB) *Projects {
	t.Helper()
	p := &Projects{slugs: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /projects/api/projects/{id}", p.get)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p.URL = srv.URL + "/projects"
	return p
}

// Add makes the project id known by its slug. A slug never changes and qits-system keeps a known
// one, so Env.Reset leaves the projects alone.
func (p *Projects) Add(id, slug string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.slugs[id] = slug
}

func (p *Projects) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p.mu.Lock()
	slug, ok := p.slugs[id]
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"project": map[string]any{"id": id, "slug": slug}})
}
