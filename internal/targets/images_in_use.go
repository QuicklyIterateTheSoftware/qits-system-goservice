package targets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/protocol"
	"qits.wohlben.eu/qits-system-goservice/internal/store"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// The images in use on the targets (qits-5448, GET /system/api/pins/images-in-use). qits-artifacts
// deletes the tags nothing keeps, so every image of the platform's registry that a container on a
// target uses is named here, whoever started the container: an ad-hoc agent, the network-access
// companion, a person.
//
// A runner lists its own containers only (LIST_CONTAINERS), but a dry run of its image cleanup
// (GC_IMAGES) looks at every container of the node and marks each image one uses IN_USE, by reference
// and by image id, with all its tags. That is asked here, so no runner has to change. A stopped
// container counts like a running one: it can be started again, and the host cleanup keeps its image
// too.
//
// They are not in GET /system/api/pins, whose versions qits-maintenance counts as deployed: every
// provider would then have to satisfy the pacts of each old image some container still uses.

// The shapes of the API, as docs/openapi.yml has them.
type (
	ImagesInUse       = apigen.ImagesInUse
	ImageInUse        = apigen.ImageInUse
	ImagesInUseTarget = apigen.ImagesInUseTarget
)

// NeverReadGrace is how long after it was last seen a target that never gave a list holds the registry
// gc up. It covers a restart of this service and a machine that is off for the night. After it, the
// target is only listed as NEVER, or one machine that does not come back would end the clean-up.
const NeverReadGrace = 24 * time.Hour

// imagesInUseRequest is a dry run: the runner removes nothing and reports what it would keep.
const imagesInUseRequest = `{"dryRun":true,"minAge":null,"keep":[],"keepPrefixes":[]}`

// imagesInUseReading is one target's list.
type imagesInUseReading struct {
	images  []string // <repo>/<image>:<tag>
	unnamed int
	at      time.Time
}

// ImagesInUse asks every connected target now and takes the last known list of the others. An answer
// is complete: when a list that should be there is not, it is an error and never a shorter list.
func (s *Service) ImagesInUse(ctx context.Context) (ImagesInUse, error) {
	now := time.Now().UTC()
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return ImagesInUse{}, err
	}
	read, failed := s.readImagesInUse(ctx, rows)
	// After the reads: a target that went away meanwhile counts with what is stored.
	stored, err := s.q.ListTargetImagesInUse(ctx)
	if err != nil {
		return ImagesInUse{}, err
	}
	known := make(map[string]imagesInUseReading, len(stored))
	for _, r := range stored {
		known[r.TargetID] = imagesInUseReading{images: r.Images, unnamed: int(r.Unnamed), at: r.ReadAt}
	}

	var problems []string
	users := map[string][]string{}
	out := ImagesInUse{GeneratedAt: now, Pins: []ImageInUse{}, Targets: make([]ImagesInUseTarget, 0, len(rows))}
	for _, t := range rows {
		if err := failed[t.ID]; err != nil {
			problems = append(problems, t.Name+" is connected, but "+syserr.MessageOf(err))
			continue
		}
		reading, source := read[t.ID], apigen.ImagesInUseTargetReadingNow
		if reading == nil {
			last, ok := known[t.ID]
			if !ok {
				if t.LastSeenAt != nil && now.Sub(*t.LastSeenAt) < NeverReadGrace {
					problems = append(problems, t.Name+" is not connected and never said which images it uses; it was last seen at "+t.LastSeenAt.UTC().Format(time.RFC3339))
					continue
				}
				if t.LastSeenAt != nil {
					s.log.Warn("a target never said which images its containers use: the registry gc does not keep them", "target", t.Name, "lastSeenAt", t.LastSeenAt.UTC())
				}
				out.Targets = append(out.Targets, ImagesInUseTarget{Name: t.Name, Reading: apigen.ImagesInUseTargetReadingNever, Unnamed: 0})
				continue
			}
			reading, source = &last, apigen.ImagesInUseTargetReadingLastKnown
		}
		at := reading.at.UTC()
		out.Targets = append(out.Targets, ImagesInUseTarget{Name: t.Name, Reading: source, ReadAt: &at, Unnamed: int32(reading.unnamed)})
		for _, ref := range reading.images {
			users[ref] = append(users[ref], t.Name)
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return ImagesInUse{}, syserr.ServiceUnavailable(syserr.ImagesInUseUnreadable,
			"the images in use are not known: "+strings.Join(problems, "; "))
	}

	for ref, names := range users {
		i := strings.LastIndex(ref, ":")
		sort.Strings(names)
		out.Pins = append(out.Pins, ImageInUse{Image: ref[:i], Version: ref[i+1:], Targets: names})
	}
	sort.Slice(out.Pins, func(i, j int) bool {
		if out.Pins[i].Image != out.Pins[j].Image {
			return out.Pins[i].Image < out.Pins[j].Image
		}
		return out.Pins[i].Version < out.Pins[j].Version
	})
	sort.Slice(out.Targets, func(i, j int) bool { return out.Targets[i].Name < out.Targets[j].Name })
	return out, nil
}

// ImagesInUseTick stores what every connected target uses now, for the time it is not connected.
func (s *Service) ImagesInUseTick(ctx context.Context) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		s.log.Warn("could not list the targets to read the images in use", "error", err)
		return
	}
	names := make(map[string]string, len(rows))
	for _, t := range rows {
		names[t.ID] = t.Name
	}
	_, failed := s.readImagesInUse(ctx, rows)
	for id, err := range failed {
		s.log.Warn("could not read which images a target's containers use", "target", names[id], "error", err)
	}
}

// readImagesInUse asks the connected ones of rows at once and stores each list. A target in neither
// map is not connected.
func (s *Service) readImagesInUse(ctx context.Context, rows []store.Target) (map[string]*imagesInUseReading, map[string]error) {
	read, failed := map[string]*imagesInUseReading{}, map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, t := range rows {
		if s.registry.AnyGreeted(t.ID) == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			reading, err := s.askImagesInUse(ctx, t)
			if err == nil {
				err = s.q.UpsertTargetImagesInUse(ctx, store.UpsertTargetImagesInUseParams{
					TargetID: t.ID, Images: reading.images, Unnamed: int32(reading.unnamed), ReadAt: reading.at,
				})
			}
			var se *syserr.Error
			if errors.As(err, &se) && se.Code == syserr.TargetOffline {
				return // it went away since: not connected
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed[t.ID] = err
				return
			}
			read[t.ID] = &reading
		}()
	}
	wg.Wait()
	return read, failed
}

func (s *Service) askImagesInUse(ctx context.Context, t store.Target) (imagesInUseReading, error) {
	// The time of the question: a container started after it may be missing.
	reading := imagesInUseReading{images: []string{}, at: time.Now().UTC()}
	within := s.cfg.Targets.ImagesInUseTimeout
	if within <= 0 {
		within = time.Minute
	}
	asked, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	gc := imagesInUseRequest
	res, err := s.docker.Do(asked, t.ID, protocol.DockerRequest{Op: protocol.DockerOpGCImages, GC: &gc})
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return reading, fmt.Errorf("its runner did not list its images within %s", within)
	case err != nil:
		return reading, err
	case res.Status == "REFUSED":
		return reading, errors.New("its runner is too old to list its images; upgrade it")
	case res.Status != "OK":
		why := res.Status
		if res.Stderr != nil && strings.TrimSpace(*res.Stderr) != "" {
			why = strings.TrimSpace(*res.Stderr)
		}
		return reading, errors.New("its runner could not list its images: " + why)
	case res.Truncated || res.Body == nil:
		return reading, errors.New("its runner's list of images is cut off")
	}

	var report struct {
		DryRun bool `json:"dryRun"`
		Kept   *[]struct {
			ID     string   `json:"id"`
			Tags   []string `json:"tags"`
			Reason string   `json:"reason"`
		} `json:"kept"`
	}
	if err := json.Unmarshal([]byte(*res.Body), &report); err != nil || !report.DryRun || report.Kept == nil {
		return reading, errors.New("its runner answered no list of images")
	}
	seen := map[string]bool{}
	for _, image := range *report.Kept {
		if image.Reason != "IN_USE" {
			continue
		}
		if len(image.Tags) == 0 {
			reading.unnamed++
			continue
		}
		for _, ref := range image.Tags {
			if !s.onOwnRegistry(ref) {
				continue
			}
			repo, tag, err := s.pins.Coordinates(ref)
			if err != nil {
				// The readers refuse the whole answer for one malformed pin.
				s.log.Warn("an image in use is not one the registry gc can keep", "target", t.Name, "image", ref, "error", err)
				continue
			}
			if pin := repo + ":" + tag; !seen[pin] {
				seen[pin] = true
				reading.images = append(reading.images, pin)
			}
		}
	}
	sort.Strings(reading.images)
	return reading, nil
}

// onOwnRegistry says whether ref is an image the platform publishes: on its registry, and not under
// one of the prefixes there that pull foreign registries through (<registry>/hub and so on).
func (s *Service) onOwnRegistry(ref string) bool {
	if host := s.addresses.RegistryHost(); host != "" && !strings.HasPrefix(ref, host+"/") {
		return false
	}
	for _, mirror := range s.addresses.RegistryMirrors() {
		if strings.HasPrefix(ref, mirror+"/") {
			return false
		}
	}
	return true
}
