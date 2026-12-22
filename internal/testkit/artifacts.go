package testkit

import (
	"context"
	"errors"
	"sync"
)

// Artifacts is a fake of what qits-system asks qits-artifacts (qits-4786): whether the registry
// holds a tag of an image. It holds every tag unless told one is missing (Missing), and answers an
// error while down (SetDown), as an unreachable qits-artifacts would to the client.
type Artifacts struct {
	mu      sync.Mutex
	down    bool
	missing map[string]bool
	asked   []string
}

// NewArtifacts is a fake qits-artifacts that holds every tag.
func NewArtifacts() *Artifacts { return &Artifacts{missing: map[string]bool{}} }

// HasImageTag answers false for a tag marked Missing, an error while down, else true.
func (a *Artifacts) HasImageTag(_ context.Context, repository, tag string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, repository+":"+tag)
	if a.down {
		return false, errors.New("qits-artifacts answered 503 (the fake is down)")
	}
	return !a.missing[repository+":"+tag], nil
}

// Missing makes the fake hold no tag of repository (qits/qits-system-runner-go).
func (a *Artifacts) Missing(repository, tag string) {
	a.mu.Lock()
	a.missing[repository+":"+tag] = true
	a.mu.Unlock()
}

// SetDown makes every answer an error (true), or serves again (false).
func (a *Artifacts) SetDown(down bool) {
	a.mu.Lock()
	a.down = down
	a.mu.Unlock()
}

// Asked are the <repository>:<tag> asked about, in order.
func (a *Artifacts) Asked() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.asked...)
}

// Reset holds every tag again and serves.
func (a *Artifacts) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.down = false
	a.missing = map[string]bool{}
	a.asked = nil
}
