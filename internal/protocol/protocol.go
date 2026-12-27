// Package protocol implements the exact WebSocket wire codec shared between
// qits-system-goservice and the target runner, qits-system-runner-godaemon. It
// was ported from the Java runner's RunnerCodec + SystemRunnerCodec +
// SystemRunnerProtocol and spells every frame as they did; qits-system-golib's
// golden frames are the wire's source now.
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

const (
	CapabilityVersion = 1
	SocketPath        = "/system/targets/socket"
	HeldField         = "heldLeases"
	AdoptedField      = "adoptedLeases"
	MaxMessageSize    = 16 * 1024 * 1024

	// Protocol frame type discriminators
	TypeHello          = "hello"
	TypeAck            = "ack"
	TypeHeartbeat      = "heartbeat"
	TypeUpgrade        = "upgrade"
	TypeRetire         = "retire"
	TypeQuarantined    = "quarantined"
	TypeReinstated     = "reinstated"
	TypeEstate         = "estate"
	TypeProbeLogin     = "probeLogin"
	TypeHealthCheck    = "healthCheck"
	TypeSignIn         = "signIn"
	TypeSignInCode     = "signInCode"
	TypeSignInCancel   = "signInCancel"
	TypeDocker         = "docker"
	TypeExec           = "exec"
	TypeInventory      = "inventory"
	TypeUsage          = "usage"
	TypeLoginState     = "loginState"
	TypeHealthChecked  = "healthChecked"
	TypeSignInProgress = "signInProgress"
	TypeDockerResult   = "docker-result"
	TypeExecResult     = "exec-result"
	TypeExecExited     = "exec-exited"
	// An image build inside a RELEASE lease on its node's shared builder (qits-5338).
	TypeImageBuild       = "image-build"
	TypeImageBuildResult = "image-build-result"
	// TypeUpgradeReady: "I pulled this version and drain now; stop giving me work" (qits-4786).
	TypeUpgradeReady = "upgradeReady"

	// Runner identity roots
	Kind       = "targets"
	EnvPrefix  = "QITS_SYSTEM_RUNNER_"
	LabelRoot  = "qits.system.runner"
	NamePrefix = "qits-system-runner"
	// ImageRepository is the archived Java runner's image repository (qits-4294): no longer a runner
	// image a target may name, kept for the registry gc's keeps of runners still on a Java version.
	ImageRepository = "qits/qits-system-runner"
	StateDir        = "/var/lib/qits-system-runner"
	RegisterPath    = "/system/api/targets/{id}/register"
	ServiceName     = "qits-system-runner"
	WorkLabelSuffix = "lease"
)

// Envelope is a decoded raw frame with its type discriminator and original JSON map.
type Envelope struct {
	Type string
	Raw  map[string]any
}

// DecodeEnvelope parses a JSON text frame into an Envelope.
func DecodeEnvelope(data []byte) (Envelope, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return Envelope{}, fmt.Errorf("malformed JSON frame: %w", err)
	}
	t, _ := m["type"].(string)
	if t == "" {
		return Envelope{}, fmt.Errorf("runner message has no 'type' field")
	}
	return Envelope{Type: t, Raw: m}, nil
}

// Encode serializes any frame map to JSON bytes.
func Encode(frame map[string]any) ([]byte, error) {
	return json.Marshal(frame)
}

// --- Inbound frames (runner -> qits-system) ---

type Hello struct {
	RunnerVersion     string
	CapabilityVersion int
	Slots             int
	Capabilities      map[string]any
	HeldLeases        []string
	CredentialVolume  string
	// PullsBeforeDrain is the capability pullsBeforeDrain (qits-4786): the runner pulls its new
	// image while it still serves and drains only once it says UpgradeReady. Absent reads false.
	PullsBeforeDrain bool
}

func DecodeHello(m map[string]any) Hello {
	caps, _ := m["capabilities"].(map[string]any)
	credVol := str(m, "credentialVolume")
	if credVol == "" && caps != nil {
		credVol = str(caps, "credentialVolume")
	}
	return Hello{
		RunnerVersion:     str(m, "runnerVersion"),
		CapabilityVersion: intVal(m, "capabilityVersion"),
		Slots:             intVal(m, "slots"),
		Capabilities:      caps,
		HeldLeases:        stringList(m, HeldField),
		CredentialVolume:  credVol,
		PullsBeforeDrain:  PullsBeforeDrain(caps),
	}
}

// PullsBeforeDrain reads the Hello capability pullsBeforeDrain (qits-4786): true only when the
// runner said true, so an older runner, which writes none, reads false.
func PullsBeforeDrain(caps map[string]any) bool {
	v, _ := caps["pullsBeforeDrain"].(bool)
	return v
}

// RenewsSignIn reads the Hello capability renewsSignIn (qits-4997): true only when the runner said
// true. A runner without it ignores the signIn frame's renew and reports a present login SUCCEEDED.
func RenewsSignIn(caps map[string]any) bool {
	v, _ := caps["renewsSignIn"].(bool)
	return v
}

// CapabilityProjectSessions is the Hello capability projectSessions (qits-4739): the runner gives a
// container whose lease's spec names a project that project's session volume.
const CapabilityProjectSessions = "projectSessions"

// ProjectSessions reads it: true only when the runner said true. A runner without it ignores
// spec.project and shows the container every project's session files.
func ProjectSessions(caps map[string]any) bool {
	v, _ := caps[CapabilityProjectSessions].(bool)
	return v
}

// CapabilitySharedBuilder is the Hello capability sharedBuilder (qits-5338): the runner answers
// image-build frames. One without it writes none and would never answer.
const CapabilitySharedBuilder = "sharedBuilder"

// UpgradeReady is the runner's {"type":"upgradeReady","version":"<v>"} (qits-4786): it pulled v
// and drains now. Version is always written and null when nil.
type UpgradeReady struct {
	Version *string
}

func DecodeUpgradeReady(m map[string]any) UpgradeReady {
	if v, ok := m["version"].(string); ok {
		return UpgradeReady{Version: &v}
	}
	return UpgradeReady{}
}

// BuildUpgradeReady is the runner's frame, for tests and fakes that speak as a runner.
func BuildUpgradeReady(version *string) map[string]any {
	return map[string]any{"type": TypeUpgradeReady, "version": version}
}

type LeaseReport struct {
	LeaseID          string
	State            string
	SpecHash         *string
	ExitCode         *int
	Detail           *string
	OomKills         *int64
	OomEvents        *int64
	MemoryPeakBytes  *int64
	OomKilled        *bool
	Resolvers        []string
	HasResolvers     bool
	ResolversStale   *bool
	MemoryLimitBytes *int64
	// MemoryLimitGeneration is the estate's memoryGeneration the reported MemoryLimitBytes was
	// applied for (qits-3983); nil from a runner that reports none.
	MemoryLimitGeneration *int64
	Digest                *string
}

type NodeFacts struct {
	NodeOomKills             *int64
	KernelOomKills           *int64
	MemoryMaxBytes           *int64
	MemoryTotalBytes         *int64
	BuilderMemoryBytes       *int64
	BuilderConcurrentBuilds  *int
	MemoryAvailableBytes     *int64
	SwapTotalBytes           *int64
	SwapFreeBytes            *int64
	MemoryPressureFullAvg300 *float64
	CPUCount                 *int
	CPULoad1                 *float64
	// CPUPressureSomeAvg10 and IOPressureFullAvg60 are shares of time, 0 to 100, in which some
	// process waited for a CPU, and in which all of them waited for a disk (qits-4386); nil from a
	// runner or a node that reports none.
	CPUPressureSomeAvg10 *float64
	IOPressureFullAvg60  *float64
}

type Inventory struct {
	Leases  []LeaseReport
	Volumes []string
	Node    *NodeFacts
}

func DecodeInventory(m map[string]any) (Inventory, error) {
	rawLeases, ok := m["leases"].([]any)
	if !ok {
		return Inventory{}, fmt.Errorf("inventory missing leases list")
	}
	leases := make([]LeaseReport, 0, len(rawLeases))
	for _, item := range rawLeases {
		lm, ok := item.(map[string]any)
		if !ok {
			return Inventory{}, fmt.Errorf("inventory lease entry is not an object")
		}
		lid := str(lm, "leaseId")
		st := str(lm, "state")
		if lid == "" || st == "" {
			return Inventory{}, fmt.Errorf("inventory lease missing leaseId or state")
		}
		rep := LeaseReport{
			LeaseID:               lid,
			State:                 st,
			SpecHash:              strPtr(lm, "specHash"),
			ExitCode:              intPtr(lm, "exitCode"),
			Detail:                strPtr(lm, "detail"),
			OomKills:              int64Ptr(lm, "oomKills"),
			OomEvents:             int64Ptr(lm, "oomEvents"),
			MemoryPeakBytes:       int64Ptr(lm, "memoryPeakBytes"),
			OomKilled:             boolPtr(lm, "oomKilled"),
			ResolversStale:        boolPtr(lm, "resolversStale"),
			MemoryLimitBytes:      int64Ptr(lm, "memoryLimitBytes"),
			MemoryLimitGeneration: int64Ptr(lm, "memoryLimitGeneration"),
			Digest:                strPtr(lm, "digest"),
		}
		if _, exists := lm["resolvers"]; exists && lm["resolvers"] != nil {
			rep.HasResolvers = true
			rep.Resolvers = stringList(lm, "resolvers")
		}
		leases = append(leases, rep)
	}
	var node *NodeFacts
	if nm, ok := m["node"].(map[string]any); ok {
		node = &NodeFacts{
			NodeOomKills:             int64Ptr(nm, "nodeOomKills"),
			KernelOomKills:           int64Ptr(nm, "kernelOomKills"),
			MemoryMaxBytes:           int64Ptr(nm, "memoryMaxBytes"),
			MemoryTotalBytes:         int64Ptr(nm, "memoryTotalBytes"),
			BuilderMemoryBytes:       int64Ptr(nm, "builderMemoryBytes"),
			BuilderConcurrentBuilds:  intPtr(nm, "builderConcurrentBuilds"),
			MemoryAvailableBytes:     int64Ptr(nm, "memoryAvailableBytes"),
			SwapTotalBytes:           int64Ptr(nm, "swapTotalBytes"),
			SwapFreeBytes:            int64Ptr(nm, "swapFreeBytes"),
			MemoryPressureFullAvg300: float64Ptr(nm, "memoryPressureFullAvg300"),
			CPUCount:                 intPtr(nm, "cpuCount"),
			CPULoad1:                 float64Ptr(nm, "cpuLoad1"),
			CPUPressureSomeAvg10:     float64Ptr(nm, "cpuPressureSomeAvg10"),
			IOPressureFullAvg60:      float64Ptr(nm, "ioPressureFullAvg60"),
		}
	}
	return Inventory{
		Leases:  leases,
		Volumes: stringList(m, "volumes"),
		Node:    node,
	}, nil
}

type NodeUsage struct {
	CPUBusyPercent       *float64
	CPUCount             *int
	MemoryTotalBytes     *int64
	MemoryAvailableBytes *int64
	DiskTotalBytes       *int64
	DiskUsedBytes        *int64
}

func DecodeNodeUsage(m map[string]any) NodeUsage {
	return NodeUsage{
		CPUBusyPercent:       float64Ptr(m, "cpuBusyPercent"),
		CPUCount:             intPtr(m, "cpuCount"),
		MemoryTotalBytes:     int64Ptr(m, "memoryTotalBytes"),
		MemoryAvailableBytes: int64Ptr(m, "memoryAvailableBytes"),
		DiskTotalBytes:       int64Ptr(m, "diskTotalBytes"),
		DiskUsedBytes:        int64Ptr(m, "diskUsedBytes"),
	}
}

type LoginState struct {
	Claude string
	Kimi   string
	// Agy is the Antigravity CLI's: UNKNOWN from a runner that predates it.
	Agy       string
	CheckedAt string
	Volume    string
}

func DecodeLoginState(m map[string]any) LoginState {
	return LoginState{
		Claude:    normalizeLogin(str(m, "claude")),
		Kimi:      normalizeLogin(str(m, "kimi")),
		Agy:       normalizeLogin(str(m, "agy")),
		CheckedAt: str(m, "checkedAt"),
		Volume:    str(m, "volume"),
	}
}

func normalizeLogin(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "PRESENT":
		return "PRESENT"
	case "ABSENT":
		return "ABSENT"
	default:
		return "UNKNOWN"
	}
}

type HealthCheckItem struct {
	Name   string  `json:"name"`
	OK     bool    `json:"ok"`
	Detail *string `json:"detail"`
	// NodeMirror is what the nodeMirror check's data says of the resets (qits-5511); nil for any other check.
	NodeMirror *NodeMirrorData `json:"nodeMirror,omitempty"`
}

// NodeMirrorCheck is the runner's check of its node mirror.
const NodeMirrorCheck = "nodeMirror"

// NodeMirrorData is the part of the nodeMirror check's data that is kept, by
// git, artifacts and images: the reset generations applied, and why one that
// is asked for is not done.
type NodeMirrorData struct {
	Resets     map[string]int64  `json:"resets,omitempty"`
	ResetWaits map[string]string `json:"resetWaits,omitempty"`
}

func nodeMirrorData(m map[string]any) *NodeMirrorData {
	raw, ok := m["data"].(map[string]any)
	if !ok || str(m, "name") != NodeMirrorCheck {
		return nil
	}
	d := &NodeMirrorData{Resets: map[string]int64{}, ResetWaits: map[string]string{}}
	resets, _ := raw["resets"].(map[string]any)
	waits, _ := raw["resetWaits"].(map[string]any)
	for _, option := range []string{"git", "artifacts", "images"} {
		if applied := int64Ptr(resets, option); applied != nil {
			d.Resets[option] = *applied
		}
		if w, there := waits[option].(map[string]any); there {
			d.ResetWaits[option] = str(w, "waits")
		}
	}
	return d
}

type HealthReport struct {
	RequestID string            `json:"requestId,omitempty"`
	OK        bool              `json:"ok"`
	Detail    *string           `json:"detail"`
	Checks    []HealthCheckItem `json:"checks"`
}

func DecodeHealthChecked(m map[string]any) HealthReport {
	rep := HealthReport{
		RequestID: str(m, "requestId"),
		OK:        boolVal(m, "ok"),
		Detail:    strPtr(m, "detail"),
		Checks:    []HealthCheckItem{},
	}
	if arr, ok := m["checks"].([]any); ok {
		for _, el := range arr {
			if cm, ok := el.(map[string]any); ok {
				rep.Checks = append(rep.Checks, HealthCheckItem{
					Name:       str(cm, "name"),
					OK:         boolVal(cm, "ok"),
					Detail:     strPtr(cm, "detail"),
					NodeMirror: nodeMirrorData(cm),
				})
			}
		}
	}
	return rep
}

type SignInProgress struct {
	SignInID string  `json:"signInId"`
	Harness  string  `json:"harness"`
	State    string  `json:"state"`
	URL      *string `json:"url"`
	UserCode *string `json:"userCode"`
	Detail   *string `json:"detail"`
}

func DecodeSignInProgress(m map[string]any) (SignInProgress, error) {
	id := str(m, "signInId")
	st := str(m, "state")
	if id == "" || st == "" {
		return SignInProgress{}, fmt.Errorf("signInProgress missing signInId or state")
	}
	return SignInProgress{
		SignInID: id,
		Harness:  str(m, "harness"),
		State:    strings.ToUpper(st),
		URL:      strPtr(m, "url"),
		UserCode: strPtr(m, "userCode"),
		Detail:   strPtr(m, "detail"),
	}, nil
}

type DockerResult struct {
	RequestID string  `json:"requestId"`
	Status    string  `json:"status"`
	Body      *string `json:"body"`
	Truncated bool    `json:"truncated"`
	ExitCode  *int    `json:"exitCode"`
	Stderr    *string `json:"stderr"`
}

func DecodeDockerResult(m map[string]any) (DockerResult, error) {
	reqID := str(m, "requestId")
	status := str(m, "status")
	if reqID == "" || status == "" {
		return DockerResult{}, fmt.Errorf("docker-result missing requestId or status")
	}
	return DockerResult{
		RequestID: reqID,
		Status:    strings.ToUpper(status),
		Body:      strPtr(m, "body"),
		Truncated: boolVal(m, "truncated"),
		ExitCode:  intPtr(m, "exitCode"),
		Stderr:    strPtr(m, "stderr"),
	}, nil
}

type ExecReport struct {
	ExecID    string  `json:"execId"`
	State     string  `json:"state"`
	ExitCode  *int    `json:"exitCode"`
	OomKilled *bool   `json:"oomKilled"`
	Detail    *string `json:"detail"`
}

type ExecResult struct {
	RequestID string       `json:"requestId"`
	Status    string       `json:"status"`
	Detail    *string      `json:"detail"`
	Text      *string      `json:"text"`
	Offset    *int64       `json:"offset"`
	More      bool         `json:"more"`
	Execs     []ExecReport `json:"execs"`
}

func DecodeExecResult(m map[string]any) (ExecResult, error) {
	reqID := str(m, "requestId")
	status := str(m, "status")
	if reqID == "" || status == "" {
		return ExecResult{}, fmt.Errorf("exec-result missing requestId or status")
	}
	res := ExecResult{
		RequestID: reqID,
		Status:    strings.ToUpper(status),
		Detail:    strPtr(m, "detail"),
		Text:      strPtr(m, "text"),
		Offset:    int64Ptr(m, "offset"),
		More:      boolVal(m, "more"),
		Execs:     []ExecReport{},
	}
	if arr, ok := m["execs"].([]any); ok {
		for _, el := range arr {
			if em, ok := el.(map[string]any); ok {
				res.Execs = append(res.Execs, ExecReport{
					ExecID:    str(em, "execId"),
					State:     strings.ToUpper(str(em, "state")),
					ExitCode:  intPtr(em, "exitCode"),
					OomKilled: boolPtr(em, "oomKilled"),
					Detail:    strPtr(em, "detail"),
				})
			}
		}
	}
	return res, nil
}

type ExecExited struct {
	LeaseID string
	Report  ExecReport
}

func DecodeExecExited(m map[string]any) (ExecExited, error) {
	lid := str(m, "leaseId")
	eid := str(m, "execId")
	st := str(m, "state")
	if lid == "" || eid == "" || st == "" {
		return ExecExited{}, fmt.Errorf("exec-exited missing leaseId, execId or state")
	}
	return ExecExited{
		LeaseID: lid,
		Report: ExecReport{
			ExecID:    eid,
			State:     strings.ToUpper(st),
			ExitCode:  intPtr(m, "exitCode"),
			OomKilled: boolPtr(m, "oomKilled"),
			Detail:    strPtr(m, "detail"),
		},
	}, nil
}

// ImageBuildResult answers an image-build frame (qits-5338). A BEGIN answered OK without an Address
// has no shared builder, and Detail says why; REFUSED says wait and ask again.
type ImageBuildResult struct {
	RequestID string
	Status    string
	Address   *string
	Detail    *string
}

func DecodeImageBuildResult(m map[string]any) (ImageBuildResult, error) {
	reqID := str(m, "requestId")
	status := str(m, "status")
	if reqID == "" || status == "" {
		return ImageBuildResult{}, fmt.Errorf("image-build-result missing requestId or status")
	}
	res := ImageBuildResult{
		RequestID: reqID,
		Status:    strings.ToUpper(status),
		Address:   strPtr(m, "address"),
		Detail:    strPtr(m, "detail"),
	}
	if res.Address != nil && strings.TrimSpace(*res.Address) == "" {
		res.Address = nil
	}
	return res, nil
}

// --- Outbound frame builders (qits-system -> runner) ---

func BuildAck(slots int, adopted []string, extensions map[string]any) map[string]any {
	m := map[string]any{
		"type":              TypeAck,
		"capabilityVersion": CapabilityVersion,
		"slots":             slots,
	}
	for k, v := range extensions {
		m[k] = v
	}
	if adopted != nil {
		m[AdoptedField] = adopted
	}
	return m
}

func BuildHeartbeat() map[string]any {
	return map[string]any{"type": TypeHeartbeat}
}

func BuildUpgrade(version, image, sha256 string) map[string]any {
	return map[string]any{
		"type":    TypeUpgrade,
		"version": version,
		"image":   image,
		"sha256":  sha256,
	}
}

func BuildRetire(reason, kind string) map[string]any {
	m := map[string]any{
		"type":   TypeRetire,
		"reason": reason,
	}
	if kind != "" && kind != "SUPERSEDED" {
		m["kind"] = kind
	}
	return m
}

func BuildQuarantined(reason, since string) map[string]any {
	return map[string]any{
		"type":   TypeQuarantined,
		"reason": reason,
		"since":  since,
	}
}

func BuildReinstated(by string) map[string]any {
	return map[string]any{
		"type": TypeReinstated,
		"by":   by,
	}
}

func BuildProbeLogin() map[string]any {
	return map[string]any{"type": TypeProbeLogin}
}

func BuildHealthCheck(requestID string) map[string]any {
	return map[string]any{
		"type":      TypeHealthCheck,
		"requestId": requestID,
	}
}

// BuildSignIn asks for a sign-in. renew asks for one although the login is present (qits-4997); it is
// on the wire only when true.
func BuildSignIn(signInID, harness string, renew bool) map[string]any {
	frame := map[string]any{
		"type":     TypeSignIn,
		"signInId": signInID,
		"harness":  harness,
	}
	if renew {
		frame["renew"] = true
	}
	return frame
}

func BuildSignInCode(signInID, code string) map[string]any {
	return map[string]any{
		"type":     TypeSignInCode,
		"signInId": signInID,
		"code":     code,
	}
}

func BuildSignInCancel(signInID string) map[string]any {
	return map[string]any{
		"type":     TypeSignInCancel,
		"signInId": signInID,
	}
}

func BuildDocker(requestID, op string, name *string, tail *int, since *string, argv []string, timeoutSeconds *int) map[string]any {
	return BuildDockerRequest(requestID, DockerRequest{Op: op, Name: name, Tail: tail, Since: since, Argv: argv, TimeoutSeconds: timeoutSeconds})
}

// Docker ops this service names on its own (the runner's DockerOp, spelled as the constant's name).
const (
	DockerOpDiskUsage   = "DISK_USAGE"
	DockerOpVolumeSizes = "VOLUME_SIZES"
	// The host cleanup ops (qits-4262): unnamed, each carrying its request as the frame's gc.
	DockerOpGCImages     = "GC_IMAGES"
	DockerOpGCVolumes    = "GC_VOLUMES"
	DockerOpGCBuildCache = "GC_BUILD_CACHE"
)

// DockerRequest is one docker frame's arguments: the runner's Docker record less its requestId.
type DockerRequest struct {
	Op             string
	Name           *string
	Tail           *int
	Since          *string
	Argv           []string
	TimeoutSeconds *int
	// GC is the host cleanup ops' request, a JSON object serialized as a string (the frame's
	// "gc"); nil for every other op, which a runner reads as a dry run with its defaults.
	GC *string
}

// BuildDockerRequest encodes req as a docker frame. Every frame carries gc, null unless the op is
// a host cleanup one; a runner before it ignores the unknown field.
func BuildDockerRequest(requestID string, req DockerRequest) map[string]any {
	var argvVal any
	if req.Argv != nil {
		argvVal = req.Argv
	}
	return map[string]any{
		"type":           TypeDocker,
		"requestId":      requestID,
		"op":             req.Op,
		"name":           req.Name,
		"tail":           req.Tail,
		"since":          req.Since,
		"argv":           argvVal,
		"timeoutSeconds": req.TimeoutSeconds,
		"gc":             req.GC,
	}
}

func BuildExec(requestID, op, leaseID string, execID *string, argv []string, env map[string]string, workdir *string, offset *int64, workKey *string, secretEnv *bool, execIDs []string, secretFiles bool) map[string]any {
	if env == nil {
		env = map[string]string{}
	}
	var argvVal any
	if argv != nil {
		argvVal = argv
	}
	var execIDsVal any
	if len(execIDs) > 0 {
		execIDsVal = execIDs
	}
	m := map[string]any{
		"type":       TypeExec,
		"requestId":  requestID,
		"op":         op,
		"leaseId":    leaseID,
		"execId":     execID,
		"argv":       argvVal,
		"env":        env,
		"workdir":    workdir,
		"offset":     offset,
		"workVolume": workKey,
		"secretEnv":  secretEnv,
		"execIds":    execIDsVal,
	}
	if secretFiles {
		m["secretFiles"] = true
	}
	return m
}

// The ops of an image-build frame.
const (
	ImageBuildOpBegin = "BEGIN"
	ImageBuildOpEnd   = "END"
)

// BuildImageBuild begins or ends an image build in a lease on its node's shared builder. image is
// nil for an END.
func BuildImageBuild(requestID, op, leaseID, buildID string, image *string) map[string]any {
	return map[string]any{
		"type":      TypeImageBuild,
		"requestId": requestID,
		"op":        op,
		"leaseId":   leaseID,
		"buildId":   buildID,
		"image":     image,
	}
}

// BuildEstate encodes the whole desired state of a target. hostCleanup is its host cleanup scope
// (qits-4262); anything but NODE is sent as OWN, the fail-safe default.
func BuildEstate(leases []map[string]any, purges, warmImages, workVolumes []string, hostCleanup string) map[string]any {
	if leases == nil {
		leases = []map[string]any{}
	}
	if purges == nil {
		purges = []string{}
	}
	if warmImages == nil {
		warmImages = []string{}
	}
	if workVolumes == nil {
		workVolumes = []string{}
	}
	if hostCleanup != apigen.HostCleanupNode.String() {
		hostCleanup = apigen.HostCleanupOwn.String()
	}
	return map[string]any{
		"type":        TypeEstate,
		"leases":      leases,
		"purges":      purges,
		"warmImages":  warmImages,
		"workVolumes": workVolumes,
		"hostCleanup": hostCleanup,
	}
}

// --- Secret key detection (as the Java runner's SecretKeys.java did) ---

var secretMarkers = []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "CREDENTIAL", "PRIVATE_KEY", "API_KEY", "AUTH"}

// IsSecretKey reports whether an environment variable name looks like a credential.
func IsSecretKey(name string) bool {
	upper := strings.ToUpper(name)
	for _, marker := range secretMarkers {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

// --- decoding helpers ---

func str(m map[string]any, k string) string {
	v, ok := m[k]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func strPtr(m map[string]any, k string) *string {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		s = fmt.Sprint(v)
	}
	return &s
}

func intVal(m map[string]any, k string) int {
	p := intPtr(m, k)
	if p == nil {
		return 0
	}
	return *p
}

func intPtr(m map[string]any, k string) *int {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		n := int(x)
		return &n
	case int:
		return &x
	case int64:
		n := int(x)
		return &n
	default:
		return nil
	}
}

func int64Ptr(m map[string]any, k string) *int64 {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		n := int64(x)
		return &n
	case int64:
		return &x
	case int:
		n := int64(x)
		return &n
	default:
		return nil
	}
}

func float64Ptr(m map[string]any, k string) *float64 {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		return &x
	case int:
		f := float64(x)
		return &f
	case int64:
		f := float64(x)
		return &f
	default:
		return nil
	}
}

func boolVal(m map[string]any, k string) bool {
	p := boolPtr(m, k)
	return p != nil && *p
}

func boolPtr(m map[string]any, k string) *bool {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func stringList(m map[string]any, k string) []string {
	arr, ok := m[k].([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		if el != nil {
			out = append(out, fmt.Sprint(el))
		}
	}
	return out
}
