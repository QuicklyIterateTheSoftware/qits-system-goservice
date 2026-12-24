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

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// SlotType matches SlotType.java in exact priority order (WORKSPACE, RELEASE, IMAGE_BUILD).
// ADHOC (qits-4754) is no target's: a person's CLI claims the lease and runs it on their machine.
// The CI type is removed (qits-4010): qits-ci is retired.
// The AGENT type is removed (qits-4213): qits-agents is retired.
// The DESK type is removed (qits-4856): the desk runs in a reserved WORKSPACE lease.
// It is a text and not apigen.SlotType, because PoolDesk is one too.
type SlotType = string

// PoolDesk is what a reserved WORKSPACE lease counts as when leases are placed (SlotTypeCounted): the
// slots a target keeps apart for the projects' own agents, its reservations.desk, maximums.desk and
// used.desk. It is the name of a pool, not a type a lease can have: nothing stores it, and
// ParseSlotType does not answer it.
const PoolDesk SlotType = "desk"

// AllSlotTypes are what a target counts, in reservation priority order: the types it runs, and the
// desk pool. ADHOC is not one.
var AllSlotTypes = []SlotType{
	apigen.SlotTypeWorkspace.String(),
	PoolDesk,
	apigen.SlotTypeRelease.String(),
	apigen.SlotTypeImageBuild.String(),
}

func ParseSlotType(s string) (SlotType, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case apigen.SlotTypeWorkspace.String():
		return apigen.SlotTypeWorkspace.String(), true
	case apigen.SlotTypeRelease.String():
		return apigen.SlotTypeRelease.String(), true
	case apigen.SlotTypeImageBuild.String():
		return apigen.SlotTypeImageBuild.String(), true
	case apigen.SlotTypeAdhoc.String():
		return apigen.SlotTypeAdhoc.String(), true
	default:
		return "", false
	}
}

func UsesReleaseMemory(s SlotType) bool {
	return s == apigen.SlotTypeRelease.String() || s == apigen.SlotTypeImageBuild.String()
}

// CountsSlots says whether a lease of this type takes one of a target's slots. Release work takes
// release memory instead, and an ADHOC lease takes nothing of a target.
func CountsSlots(s SlotType) bool {
	return s == apigen.SlotTypeWorkspace.String() || s == PoolDesk
}

// CountedAs is the slot type a lease of type s counts as when leases are placed: its own, and
// PoolDesk for a reserved one.
func CountedAs(s SlotType, reserved bool) SlotType {
	if reserved {
		return PoolDesk
	}
	return s
}

// ParsePool reads a member of a target's slot counts: workspace or desk.
func ParsePool(s string) (SlotType, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "workspace":
		return apigen.SlotTypeWorkspace.String(), true
	case PoolDesk:
		return PoolDesk, true
	}
	return "", false
}

// parseCounted reads the slot type the aggregate queries over leases count a lease as.
func parseCounted(s string) (SlotType, bool) {
	if s == PoolDesk {
		return PoolDesk, true
	}
	return ParseSlotType(s)
}

// OnTarget says whether a target runs leases of this type.
func OnTarget(s SlotType) bool { return s != apigen.SlotTypeAdhoc.String() }

func NeedsSignIn(s SlotType) bool {
	return s == apigen.SlotTypeWorkspace.String() || s == PoolDesk
}

func ParseLeaseState(s string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case apigen.ListLeasesStateQueued.String():
		return apigen.ListLeasesStateQueued.String(), true
	case apigen.ListLeasesStateGranted.String():
		return apigen.ListLeasesStateGranted.String(), true
	case apigen.ListLeasesStateRunning.String():
		return apigen.ListLeasesStateRunning.String(), true
	case apigen.ListLeasesStateExited.String():
		return apigen.ListLeasesStateExited.String(), true
	case apigen.ListLeasesStateFailed.String():
		return apigen.ListLeasesStateFailed.String(), true
	case apigen.ListLeasesStateEnding.String():
		return apigen.ListLeasesStateEnding.String(), true
	case apigen.ListLeasesStateEnded.String():
		return apigen.ListLeasesStateEnded.String(), true
	default:
		return "", false
	}
}

// Occupying says whether a lease in this state holds its place on a target.
func Occupying(s string) bool {
	return s == apigen.ListLeasesStateGranted.String() || s == apigen.ListLeasesStateRunning.String() || s == apigen.ListLeasesStateEnding.String()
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

// ValidateSpec checks a lease spec object (image, limits, env, user) and returns canonical bytes + hash. Whether
// a runner can read it is requireReadable's.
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
			if slotType != apigen.SlotTypeRelease.String() || s != "rootless-buildkit" {
				return nil, nil, "", syserr.BadRequest("QITS_RELEASE_IMAGE_BUILDER is only allowed with value rootless-buildkit on a RELEASE lease")
			}
		}
	}
	// Nor does the runner start a lease as root (SlotPolicy.root).
	if user, ok := specUser(spec["user"]); ok && RootUser(user) {
		return nil, nil, "", syserr.BadRequest("A slot never runs as root (spec.user " + user + ")")
	}
	if err := validateSpecProject(spec, slotType); err != nil {
		return nil, nil, "", err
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

// hasSecretEnvKey reports whether any env key names a secret, as the Java
// runner's SecretKeys.isSecret() did.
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
