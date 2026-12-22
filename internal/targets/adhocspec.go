package targets

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// AdhocSpec is all that a person's CLI gets to start (qits-4754). No runner's slot policy stands
// between it and that person's Docker, so it has these fields and no others: nothing in it can ask
// for a mount, a privilege or a network.
type AdhocSpec struct {
	Image  string            `json:"image"`
	Env    map[string]string `json:"env,omitempty"`
	User   string            `json:"user,omitempty"`
	Limits *AdhocLimits      `json:"limits,omitempty"`
}

// AdhocLimits are the container's limits.
type AdhocLimits struct {
	Memory      string `json:"memory,omitempty"`
	MemorySwap  string `json:"memorySwap,omitempty"`
	PidsLimit   *int64 `json:"pidsLimit,omitempty"`
	CPUs        string `json:"cpus,omitempty"`
	OOMScoreAdj *int   `json:"oomScoreAdj,omitempty"`
}

var (
	adhocSpecKeys  = []string{"image", "env", "user", "limits"}
	adhocLimitKeys = []string{"memory", "memorySwap", "pidsLimit", "cpus", "oomScoreAdj"}

	// reImagePath is what follows the registry in an image reference: repository, tag, digest.
	reImagePath = regexp.MustCompile(`^([a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*)` +
		`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)
	reEnvKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	reSpecUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(?::[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
)

// adhocSpec checks the spec of an ADHOC lease, beyond ValidateSpec, and answers it built from its
// known fields. An error never shows an env value.
func adhocSpec(spec map[string]any, registry string, slotImages []string) (map[string]any, error) {
	if err := onlyKeys("spec", spec, adhocSpecKeys); err != nil {
		return nil, err
	}
	if v := spec["limits"]; v != nil {
		limits, ok := v.(map[string]any)
		if !ok {
			return nil, syserr.BadRequest("spec.limits is an object")
		}
		if err := onlyKeys("spec.limits", limits, adhocLimitKeys); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, syserr.BadRequest("spec could not be encoded as JSON")
	}
	s, err := readAdhocSpec(raw)
	if err != nil {
		return nil, syserr.BadRequest("spec of an ADHOC lease: " + err.Error())
	}
	if !ownSlotImage(s.Image, registry, slotImages) {
		return nil, syserr.BadRequest("spec.image of an ADHOC lease is a slot image in this platform's own registry, with the registry in its name; not " + strconv.Quote(s.Image))
	}
	if s.User != "" && !reSpecUser.MatchString(s.User) {
		return nil, syserr.BadRequest("spec.user is a user or user:group")
	}
	for k, v := range s.Env {
		if !reEnvKey.MatchString(k) {
			return nil, syserr.BadRequest("spec.env has a key that is no variable name: " + strconv.Quote(k))
		}
		if strings.ContainsRune(v, 0) {
			return nil, syserr.BadRequest("spec.env." + k + " has a NUL character")
		}
	}
	if err := checkAdhocLimits(s.Limits); err != nil {
		return nil, err
	}
	clean, err := json.Marshal(s)
	if err != nil {
		return nil, syserr.BadRequest("spec could not be encoded as JSON")
	}
	var out map[string]any
	return out, json.Unmarshal(clean, &out)
}

// readAdhocSpec reads the known fields. Its error names a field, never a value.
func readAdhocSpec(raw []byte) (AdhocSpec, error) {
	var s AdhocSpec
	if err := json.Unmarshal(raw, &s); err != nil {
		var typed *json.UnmarshalTypeError
		if errors.As(err, &typed) {
			return AdhocSpec{}, fmt.Errorf("%s has the wrong type", typed.Field)
		}
		return AdhocSpec{}, errors.New("it is not readable")
	}
	return s, nil
}

func onlyKeys(where string, m map[string]any, known []string) error {
	for _, k := range SortedKeys(m) {
		if !slices.Contains(known, k) {
			return syserr.BadRequest(fmt.Sprintf("%s of an ADHOC lease has only %s; not %s", where, strings.Join(known, ", "), strconv.Quote(k)))
		}
	}
	return nil
}

func checkAdhocLimits(l *AdhocLimits) error {
	if l == nil {
		return nil
	}
	for name, size := range map[string]string{"memory": l.Memory, "memorySwap": l.MemorySwap} {
		if size == "" || name == "memorySwap" && size == "-1" {
			continue
		}
		if _, ok := ParseDockerSize(size); !ok {
			return syserr.BadRequest("spec.limits." + name + " is not a valid docker size: " + strconv.Quote(size))
		}
	}
	if l.CPUs != "" {
		if n, err := strconv.ParseFloat(l.CPUs, 64); err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return syserr.BadRequest("spec.limits.cpus is a number of CPUs, not " + strconv.Quote(l.CPUs))
		}
	}
	if l.OOMScoreAdj != nil && (*l.OOMScoreAdj < -1000 || *l.OOMScoreAdj > 1000) {
		return syserr.BadRequest("spec.limits.oomScoreAdj is between -1000 and 1000")
	}
	return nil
}

// ownSlotImage says whether image is <registry>/<slot image>, with a tag, a sha256 digest or both.
// The registry must be there and match exactly: Docker takes a name without one from Docker Hub.
// imageAllowed, which the other slot types use, ignores the registry and matches a bare prefix.
func ownSlotImage(image, registry string, slotImages []string) bool {
	registry = strings.TrimRight(strings.TrimSpace(registry), "/")
	if registry == "" {
		return false
	}
	path, ok := strings.CutPrefix(image, registry+"/")
	if !ok {
		return false
	}
	m := reImagePath.FindStringSubmatch(path)
	if m == nil {
		return false
	}
	repo := m[1]
	for _, allowed := range slotImages {
		allowed = strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(allowed), registry+"/"), "/")
		if allowed == "" {
			continue
		}
		if repo == allowed || strings.HasPrefix(repo, strings.TrimRight(allowed, "/")+"/") {
			return true
		}
	}
	return false
}
