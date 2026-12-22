// Package targets implements the full qits-system target & lease control plane:
// SlotAllocator, target lifecycle, lease lifecycle, work volumes, warm images,
// release preparers, login issue tracking (with DB-persisted sightings),
// audit log, eventstream publishing, and background deadlines/retention.
package targets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// SlotType matches SlotType.java in exact priority order (WORKSPACE, DESK, RELEASE, IMAGE_BUILD).
// ADHOC (qits-4754) is no target's: a person's CLI claims the lease and runs it on their machine.
// The CI type is removed (qits-4010): qits-ci is retired.
// The AGENT type is removed (qits-4213): qits-agents is retired.
type SlotType string

const (
	SlotWorkspace  SlotType = "WORKSPACE"
	SlotDesk       SlotType = "DESK"
	SlotRelease    SlotType = "RELEASE"
	SlotImageBuild SlotType = "IMAGE_BUILD"
	SlotAdhoc      SlotType = "ADHOC"
)

// AllSlotTypes are the types a target runs, in reservation priority order. ADHOC is not one.
var AllSlotTypes = []SlotType{
	SlotWorkspace,
	SlotDesk,
	SlotRelease,
	SlotImageBuild,
}

func ParseSlotType(s string) (SlotType, bool) {
	switch SlotType(strings.ToUpper(strings.TrimSpace(s))) {
	case SlotWorkspace:
		return SlotWorkspace, true
	case SlotDesk:
		return SlotDesk, true
	case SlotRelease:
		return SlotRelease, true
	case SlotImageBuild:
		return SlotImageBuild, true
	case SlotAdhoc:
		return SlotAdhoc, true
	default:
		return "", false
	}
}

func (s SlotType) UsesReleaseMemory() bool {
	return s == SlotRelease || s == SlotImageBuild
}

// CountsSlots says whether a lease of this type takes one of a target's slots. Release work takes
// release memory instead, and an ADHOC lease takes nothing of a target.
func (s SlotType) CountsSlots() bool {
	return s == SlotWorkspace || s == SlotDesk
}

// OnTarget says whether a target runs leases of this type.
func (s SlotType) OnTarget() bool { return s != SlotAdhoc }

func (s SlotType) NeedsSignIn() bool {
	return s == SlotWorkspace || s == SlotDesk
}

// LeaseState matches LeaseState.java.
type LeaseState string

const (
	LeaseQueued  LeaseState = "QUEUED"
	LeaseGranted LeaseState = "GRANTED"
	LeaseRunning LeaseState = "RUNNING"
	LeaseExited  LeaseState = "EXITED"
	LeaseFailed  LeaseState = "FAILED"
	LeaseEnding  LeaseState = "ENDING"
	LeaseEnded   LeaseState = "ENDED"
)

func ParseLeaseState(s string) (LeaseState, bool) {
	switch LeaseState(strings.ToUpper(strings.TrimSpace(s))) {
	case LeaseQueued:
		return LeaseQueued, true
	case LeaseGranted:
		return LeaseGranted, true
	case LeaseRunning:
		return LeaseRunning, true
	case LeaseExited:
		return LeaseExited, true
	case LeaseFailed:
		return LeaseFailed, true
	case LeaseEnding:
		return LeaseEnding, true
	case LeaseEnded:
		return LeaseEnded, true
	default:
		return "", false
	}
}

func (s LeaseState) Occupying() bool {
	return s == LeaseGranted || s == LeaseRunning || s == LeaseEnding
}

// --- DockerSizes (binary units, matching DockerSizes.java) ---

const (
	MBBytes = 1024 * 1024
	GiB     = 1024.0 * 1024.0 * 1024.0
)

var dockerSizeRe = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([bBkKmMgGtT]?)[bB]?\s*$`)

// ParseDockerSize parses docker memory size strings ("6g", "512m", "128M", "1073741824").
func ParseDockerSize(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	m := dockerSizeRe.FindStringSubmatch(s)
	if len(m) < 3 {
		return 0, false
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val < 0 {
		return 0, false
	}
	var unit float64
	switch strings.ToLower(m[2]) {
	case "", "b":
		unit = 1
	case "k":
		unit = 1024
	case "m":
		unit = 1024 * 1024
	case "g":
		unit = 1024 * 1024 * 1024
	case "t":
		unit = 1024 * 1024 * 1024 * 1024
	default:
		return 0, false
	}
	return int64(math.Round(val * unit)), true
}

// FormatDockerSize renders bytes concisely like "6g", "512m", "128k".
func FormatDockerSize(bytes int64) string {
	if bytes <= 0 {
		return "0b"
	}
	const (
		g = 1024 * 1024 * 1024
		m = 1024 * 1024
		k = 1024
	)
	if bytes%g == 0 {
		return fmt.Sprintf("%dg", bytes/g)
	}
	if bytes%m == 0 {
		return fmt.Sprintf("%dm", bytes/m)
	}
	if bytes%k == 0 {
		return fmt.Sprintf("%dk", bytes/k)
	}
	return fmt.Sprintf("%db", bytes)
}

// ChargeOfSpec reads spec.limits.memory in bytes (0 if absent/unparseable).
func ChargeOfSpec(specBytes []byte) int64 {
	if len(specBytes) == 0 {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(specBytes, &m); err != nil {
		return 0
	}
	limits, _ := m["limits"].(map[string]any)
	if limits == nil {
		return 0
	}
	mem, _ := limits["memory"].(string)
	b, ok := ParseDockerSize(mem)
	if !ok {
		return 0
	}
	return b
}

// --- LeaseSpecs canonicalization & validation (matching LeaseSpecs.java) ---

// CanonicalJSON marshals v with recursively sorted map keys (Go's json.Marshal
// already sorts map keys deterministically).
func CanonicalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// SpecHash computes the SHA-256 hex digest of a canonical spec JSON.
func SpecHash(canonicalSpec []byte) string {
	sum := sha256.Sum256(canonicalSpec)
	return hex.EncodeToString(sum[:])
}

// ValidateSpec checks a lease spec object (image, limits, mountPolicy, env) and returns canonical bytes + hash.
func ValidateSpec(spec map[string]any, slotType SlotType, allowedImagePrefixes []string) (map[string]any, []byte, string, error) {
	if spec == nil {
		return nil, nil, "", syserr.BadRequest("A lease needs a spec object")
	}
	image, _ := spec["image"].(string)
	image = strings.TrimSpace(image)
	if image == "" {
		return nil, nil, "", syserr.BadRequest("spec.image is required")
	}
	if len(allowedImagePrefixes) > 0 && !imageAllowed(image, allowedImagePrefixes) {
		return nil, nil, "", syserr.BadRequest("spec.image is not an allowed slot image: " + image)
	}
	if limits, ok := spec["limits"].(map[string]any); ok && limits != nil {
		if mem, ok := limits["memory"].(string); ok && strings.TrimSpace(mem) != "" {
			if _, valid := ParseDockerSize(mem); !valid {
				return nil, nil, "", syserr.BadRequest("spec.limits.memory is not a valid docker size: " + mem)
			}
		}
	}
	if mp, exists := spec["mountPolicy"]; exists && mp != nil {
		s, ok := mp.(string)
		if !ok || (s != "STANDARD" && s != "ISOLATED" && s != "GIT_READ_ONLY") {
			return nil, nil, "", syserr.BadRequest("spec.mountPolicy must be STANDARD, ISOLATED, or GIT_READ_ONLY")
		}
	}
	if env, ok := spec["env"].(map[string]any); ok && env != nil {
		// The runner fails a lease that sets a key its slot policy owns (SlotPolicy.OWNED_ENV); the
		// door refuses it, as the Java service did, rather than grant a slot to a lease that will fail.
		for _, key := range policyEnvKeys {
			if _, has := env[key]; has {
				return nil, nil, "", syserr.BadRequestCode(EnvKeyNotAllowed, "spec.env."+key+" is set by the slot's policy, not by a lease")
			}
		}
		if val, has := env["QITS_RELEASE_IMAGE_BUILDER"]; has && val != nil {
			s, _ := val.(string)
			if slotType != SlotRelease || s != "rootless-buildkit" {
				return nil, nil, "", syserr.BadRequest("QITS_RELEASE_IMAGE_BUILDER is only allowed with value rootless-buildkit on a RELEASE lease")
			}
		}
	}
	// Nor does the runner start a lease as root (SlotPolicy.root).
	if user, ok := specUser(spec["user"]); ok && RootUser(user) {
		return nil, nil, "", syserr.BadRequest("A slot never runs as root (spec.user " + user + ")")
	}
	canon, err := CanonicalJSON(spec)
	if err != nil {
		return nil, nil, "", syserr.BadRequest("spec could not be encoded as JSON")
	}
	return spec, canon, SpecHash(canon), nil
}

// EnvKeyNotAllowed refuses a spec env key the slot's policy owns (Java TargetRefusal).
const EnvKeyNotAllowed = "ENV_KEY_NOT_ALLOWED"

// policyEnvKeys are the env keys the runner's slot policy owns, exactly its SlotPolicy.OWNED_ENV:
// BUILDKIT_HOST is the build plane's, CLAUDE_CONFIG_DIR the credential volume's, HOME the image's.
var policyEnvKeys = []string{"BUILDKIT_HOST", "CLAUDE_CONFIG_DIR", "HOME"}

// specUser is spec.user as text, when it is a string or a number.
func specUser(v any) (string, bool) {
	switch u := v.(type) {
	case string:
		return strings.TrimSpace(u), true
	case float64:
		return strconv.FormatFloat(u, 'f', -1, 64), true
	case json.Number:
		return u.String(), true
	}
	return "", false
}

// RootUser reports whether user is root as the runner's SlotPolicy.root judges it: the uid
// before any ":group", trimmed and lowercased, is "root" or one or more zeros.
func RootUser(user string) bool {
	uid := strings.TrimSpace(user)
	if colon := strings.IndexByte(uid, ':'); colon >= 0 {
		uid = uid[:colon]
	}
	uid = strings.ToLower(uid)
	return uid == "root" || (uid != "" && strings.Trim(uid, "0") == "")
}

func imageAllowed(image string, prefixes []string) bool {
	// Strip registry host if present (first segment containing '.' or ':').
	repo := image
	if slash := strings.IndexByte(repo, '/'); slash > 0 {
		first := repo[:slash]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			repo = repo[slash+1:]
		}
	}
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(image, p) || strings.HasPrefix(repo, p) {
			return true
		}
	}
	return false
}

// MountPolicyOf extracts spec.mountPolicy if present.
func MountPolicyOf(specBytes []byte) string {
	if len(specBytes) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(specBytes, &m); err != nil {
		return ""
	}
	s, _ := m["mountPolicy"].(string)
	return strings.TrimSpace(s)
}

// SupportsReleaseIsolation checks whether target capabilities report releaseIsolation=true.
func SupportsReleaseIsolation(capsBytes []byte) bool {
	if len(capsBytes) == 0 {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(capsBytes, &m); err != nil {
		return false
	}
	v, _ := m["releaseIsolation"].(bool)
	return v
}

// RedactSpec returns a copy of spec with every env value replaced by "<redacted>"
// matching LeaseSpecs.redacted().
func RedactSpec(specBytes []byte) map[string]any {
	if len(specBytes) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(specBytes, &m); err != nil {
		return nil
	}
	if env, ok := m["env"].(map[string]any); ok {
		redacted := make(map[string]any, len(env))
		for k := range env {
			redacted[k] = "<redacted>"
		}
		m["env"] = redacted
	}
	return m
}

// ResolveOwnerApp resolves the logical owner application name from JWT subject
// (matching OwnerIdentity.java: strips leading "<env>-" prefix like "dev-qits-workspaces" -> "qits-workspaces").
func ResolveOwnerApp(subject, env string) string {
	s := strings.TrimSpace(subject)
	if s == "" {
		return ""
	}
	if env != "" {
		prefix := env + "-"
		if strings.HasPrefix(s, prefix) {
			return s[len(prefix):]
		}
	}
	for _, p := range []string{"dev-", "prod-", "staging-", "test-"} {
		if strings.HasPrefix(s, p) && strings.HasPrefix(s[len(p):], "qits-") {
			return s[len(p):]
		}
	}
	return s
}

// SortedKeys returns map keys in lexicographical order.
func SortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func ptrStr(s string) *string { return &s }
func ptrInt(v int) *int       { return &v }
func ptrInt32(v int32) *int32 { return &v }
func ptrBool(v bool) *bool    { return &v }

func strOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func int32OrZero(p *int32) int {
	if p == nil {
		return 0
	}
	return int(*p)
}

func parseInt32(v int) *int32 {
	x := int32(v)
	return &x
}

// hasSecretEnvKey reports whether any env key names a secret, matching
// qits-system-runner-daemon's SecretKeys.isSecret().
func hasSecretEnvKey(env map[string]string) bool {
	for k := range env {
		if isSecretEnvKey(k) {
			return true
		}
	}
	return false
}

func isSecretEnvKey(key string) bool {
	upper := strings.ToUpper(key)
	var segments []string
	start := -1
	for i := 0; i <= len(upper); i++ {
		isAlnum := i < len(upper) && ((upper[i] >= 'A' && upper[i] <= 'Z') || (upper[i] >= '0' && upper[i] <= '9'))
		if isAlnum {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			segments = append(segments, upper[start:i])
			start = -1
		}
	}
	if len(segments) == 0 {
		return false
	}
	for i, seg := range segments {
		switch seg {
		case "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "CREDENTIALS", "APIKEY", "AUTHORIZATION":
			return true
		case "KEY":
			if i > 0 && (segments[i-1] == "API" || segments[i-1] == "PRIVATE") {
				return true
			}
		case "HEADER":
			if i > 0 && segments[i-1] == "AUTH" {
				return true
			}
		}
	}
	return segments[len(segments)-1] == "AUTH"
}
