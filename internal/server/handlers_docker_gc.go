package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// A target's host cleanup (qits-4262): POST /system/api/targets/{id}/docker/gc/images | volumes |
// build-cache. Each validates its body, relays it to the target's runner as a docker frame whose
// gc carries the request JSON, and answers the runner's report without its targetId. What the runner may remove
// is the target's hostCleanup scope, which reaches it in every Estate, never this request.

// gcImagesRequest is GC_IMAGES' body and gc, the shape qits-containers-service's gc/images took.
type gcImagesRequest struct {
	DryRun       *bool    `json:"dryRun"`
	MinAge       *string  `json:"minAge"`
	Keep         []string `json:"keep"`
	KeepPrefixes []string `json:"keepPrefixes"`
}

// gcVolumesRequest is GC_VOLUMES' body and gc.
type gcVolumesRequest struct {
	DryRun *bool   `json:"dryRun"`
	MinAge *string `json:"minAge"`
}

// gcBuildCacheRequest is GC_BUILD_CACHE's body and gc.
type gcBuildCacheRequest struct {
	DryRun                  *bool  `json:"dryRun"`
	KeepStorageBytes        *int64 `json:"keepStorageBytes"`
	BuilderKeepStorageBytes *int64 `json:"builderKeepStorageBytes"`
}

func (s *Server) handleTargetDockerGCImages(w http.ResponseWriter, r *http.Request) {
	var body gcImagesRequest
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	minAge, err := gcMinAge(body.MinAge)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	keep := body.Keep
	if keep == nil {
		keep = []string{}
	}
	keepPrefixes := body.KeepPrefixes
	if keepPrefixes == nil {
		keepPrefixes = []string{}
	}
	s.relayTargetGC(w, r, protocol.DockerOpGCImages, struct {
		DryRun       bool     `json:"dryRun"`
		MinAge       *string  `json:"minAge"`
		Keep         []string `json:"keep"`
		KeepPrefixes []string `json:"keepPrefixes"`
	}{gcDryRun(body.DryRun), minAge, keep, keepPrefixes})
}

func (s *Server) handleTargetDockerGCVolumes(w http.ResponseWriter, r *http.Request) {
	var body gcVolumesRequest
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	minAge, err := gcMinAge(body.MinAge)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	s.relayTargetGC(w, r, protocol.DockerOpGCVolumes, struct {
		DryRun bool    `json:"dryRun"`
		MinAge *string `json:"minAge"`
	}{gcDryRun(body.DryRun), minAge})
}

func (s *Server) handleTargetDockerGCBuildCache(w http.ResponseWriter, r *http.Request) {
	var body gcBuildCacheRequest
	if err := decodeJSON(r, &body); err != nil {
		syserr.WriteError(w, err)
		return
	}
	if body.KeepStorageBytes != nil && *body.KeepStorageBytes < 0 {
		syserr.WriteError(w, syserr.BadRequest(fmt.Sprintf("keepStorageBytes is at least 0, not %d", *body.KeepStorageBytes)))
		return
	}
	if body.BuilderKeepStorageBytes != nil && *body.BuilderKeepStorageBytes < 0 {
		syserr.WriteError(w, syserr.BadRequest(fmt.Sprintf("builderKeepStorageBytes is at least 0, not %d", *body.BuilderKeepStorageBytes)))
		return
	}
	s.relayTargetGC(w, r, protocol.DockerOpGCBuildCache, struct {
		DryRun                  bool   `json:"dryRun"`
		KeepStorageBytes        *int64 `json:"keepStorageBytes"`
		BuilderKeepStorageBytes *int64 `json:"builderKeepStorageBytes"`
	}{gcDryRun(body.DryRun), body.KeepStorageBytes, body.BuilderKeepStorageBytes})
}

// relayTargetGC sends op with gc as its request to the target's runner and writes the runner's
// report as the answer: 404 no such target, 409 not connected or a runner that refuses the op,
// 502 the runner's FAILED (its detail as the message), 504 no answer within the op's deadline.
func (s *Server) relayTargetGC(w http.ResponseWriter, r *http.Request, op string, gc any) {
	target, err := s.resolveTarget(r, r.PathValue("id"))
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	tid, targetName := target.ID, target.Name
	raw, err := json.Marshal(gc)
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	gcJSON := string(raw)
	res, err := s.runTargetDockerRequest(r, tid, nil, protocol.DockerRequest{Op: op, GC: &gcJSON}, func(res protocol.DockerResult) error {
		return mapGCStatus(targetName, res)
	})
	if err != nil {
		syserr.WriteError(w, err)
		return
	}
	report, ok := gcReport(res.Body)
	if !ok {
		syserr.WriteError(w, syserr.BadGateway(syserr.DockerFailed, "the runner on "+targetName+" answered "+op+" with no JSON report"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(report)
}

// gcReport is the runner's report without targetId, the target's technical id: the caller named
// the target. Every other member keeps the runner's own value. False when it is no JSON object.
func gcReport(body *string) ([]byte, bool) {
	if body == nil {
		return nil, false
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*body), &members); err != nil || members == nil {
		return nil, false
	}
	delete(members, "targetId")
	report, err := json.Marshal(members)
	return report, err == nil
}

// mapGCStatus turns a host cleanup op's answer other than OK into the door's refusal. A runner
// that refuses the op is one from before host cleanup: 409, so the caller upgrades it.
func mapGCStatus(targetName string, res protocol.DockerResult) error {
	if res.Status == "REFUSED" {
		return syserr.Conflict(syserr.RunnerTooOld, "the runner on "+targetName+" is too old for host cleanup")
	}
	return mapDockerStatus(res)
}

// gcDryRun is a request's dryRun: absent or null is a dry run, so nothing is removed unless the
// caller says so (the runner reads a missing gc the same way).
func gcDryRun(v *bool) bool {
	return v == nil || *v
}

// gcMinAge validates a minAge: null or blank is the runner's default, anything else an ISO-8601
// duration of at least zero, as java.time.Duration.parse reads it (PT2H, P1D, PT90M, PT0.5S).
func gcMinAge(v *string) (*string, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	text := strings.TrimSpace(*v)
	nanos, ok := parseISODuration(text)
	if !ok || nanos < 0 {
		return nil, syserr.BadRequest(fmt.Sprintf("minAge is an ISO-8601 duration of at least zero, such as PT2H or P1D; not '%s'", *v))
	}
	return &text, nil
}

// reISODuration is java.time.Duration.parse's pattern: days, hours, minutes and seconds only.
var reISODuration = regexp.MustCompile(`(?i)^([-+]?)P(?:([-+]?[0-9]+)D)?(T(?:([-+]?[0-9]+)H)?(?:([-+]?[0-9]+)M)?(?:([-+]?[0-9]+)(?:[.,]([0-9]{0,9}))?S)?)?$`)

// parseISODuration reads text as java.time.Duration.parse does and answers its length in
// nanoseconds; false when Java would refuse it (or it overflows).
func parseISODuration(text string) (float64, bool) {
	m := reISODuration.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	days, tPart, hours, minutes, secs, frac := m[2], m[3], m[4], m[5], m[6], m[7]
	if days == "" && hours == "" && minutes == "" && secs == "" {
		return 0, false
	}
	if tPart != "" && hours == "" && minutes == "" && secs == "" {
		return 0, false
	}
	num := func(s string) (float64, bool) {
		if s == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return float64(n), true
	}
	d, ok1 := num(days)
	h, ok2 := num(hours)
	mi, ok3 := num(minutes)
	se, ok4 := num(secs)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return 0, false
	}
	total := ((d*24+h)*60+mi)*60 + se
	if frac != "" {
		f, err := strconv.ParseFloat("0."+frac, 64)
		if err != nil {
			return 0, false
		}
		if strings.HasPrefix(secs, "-") {
			f = -f
		}
		total += f
	}
	if m[1] == "-" {
		total = -total
	}
	return total * 1e9, true
}
