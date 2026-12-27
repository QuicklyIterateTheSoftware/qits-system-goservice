// Package reads implements the local Docker host, node, and swarm read models
// matching qits-system-service/system/reads.
package reads

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/dockercli"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// --- JSON defensive helpers (matching reads/Json.java) ---

func at(node any, path ...string) any {
	cur := node
	for _, step := range path {
		m, ok := cur.(map[string]any)
		if !ok || m == nil {
			return nil
		}
		cur = m[step]
	}
	return cur
}

func text(node any, field string) *string {
	return textAt(node, field)
}

func textAt(node any, path ...string) *string {
	v := at(node, path...)
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		return &x
	case bool:
		s := strconv.FormatBool(x)
		return &s
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		return &s
	default:
		return nil
	}
}

// asWritten is a text the document has as it comes.
func asWritten(p *string) json.RawMessage {
	raw, _ := json.Marshal(p)
	return raw
}

func strVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func int64At(node any, path ...string) int64 {
	v := at(node, path...)
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}

func intAt(node any, path ...string) int32 {
	return int32(int64At(node, path...))
}

func boolAt(node any, path ...string) bool {
	v := at(node, path...)
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true")
	default:
		return false
	}
}

func strMap(node any, path ...string) map[string]string {
	out := map[string]string{}
	v := at(node, path...)
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return out
	}
	for k, val := range m {
		if val == nil {
			out[k] = ""
		} else {
			out[k] = fmt.Sprint(val)
		}
	}
	return out
}

func strSlice(node any, path ...string) []string {
	out := []string{}
	v := at(node, path...)
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, el := range arr {
		if el != nil {
			out = append(out, fmt.Sprint(el))
		}
	}
	return out
}

func nodeSlice(node any, path ...string) []map[string]any {
	out := []map[string]any{}
	v := at(node, path...)
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, el := range arr {
		if m, ok := el.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func envKeys(node any, path ...string) []string {
	raw := strSlice(node, path...)
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		if idx := strings.IndexByte(entry, '='); idx >= 0 {
			out = append(out, entry[:idx])
		} else {
			out = append(out, entry)
		}
	}
	return out
}

func labelColumn(joined *string) map[string]string {
	out := map[string]string{}
	if joined == nil || strings.TrimSpace(*joined) == "" {
		return out
	}
	for _, entry := range strings.Split(*joined, ",") {
		if idx := strings.IndexByte(entry, '='); idx > 0 {
			out[strings.TrimSpace(entry[:idx])] = entry[idx+1:]
		}
	}
	return out
}

// --- HumanSize (decimal, matching reads/HumanSize.java) ---

var humanSizePattern = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([A-Za-z]*)`)

// HumanSizeToBytes parses docker's decimal HumanSize strings ("308.3GB", "286.8GB (93%)").
func HumanSizeToBytes(rendered *string) int64 {
	if rendered == nil || strings.TrimSpace(*rendered) == "" {
		return 0
	}
	val := *rendered
	if paren := strings.IndexByte(val, '('); paren >= 0 {
		val = val[:paren]
	}
	m := humanSizePattern.FindStringSubmatch(val)
	if len(m) < 3 {
		return 0
	}
	num, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	var mult float64
	switch strings.ToLower(m[2]) {
	case "", "b":
		mult = 1
	case "kb":
		mult = 1e3
	case "mb":
		mult = 1e6
	case "gb":
		mult = 1e9
	case "tb":
		mult = 1e12
	case "pb":
		mult = 1e15
	default:
		mult = 0
	}
	return int64(math.Round(num * mult))
}

// --- DTOs ---

// The shapes of the API, as docs/openapi.yml has them.
type (
	HostInfo          = apigen.HostInfo
	DiskUsage         = apigen.DiskUsage
	SwarmInfo         = apigen.SwarmInfo
	Overview          = apigen.Overview
	NodeSummary       = apigen.NodeSummary
	NodeDetail        = apigen.NodeDetail
	ContainerSummary  = apigen.ContainerSummary
	NetworkBinding    = apigen.NetworkBinding
	ContainerDetail   = apigen.ContainerDetail
	ImageSummary      = apigen.ImageSummary
	VolumeSummary     = apigen.VolumeSummary
	NetworkSummary    = apigen.NetworkSummary
	TaskSummary       = apigen.TaskSummary
	ServiceSummary    = apigen.ServiceSummary
	NetworkAttachment = apigen.NetworkAttachment
	ServiceMount      = apigen.ServiceMount
	ServiceDetail     = apigen.ServiceDetail
	ConfigSummary     = apigen.ConfigSummary
	ConfigDetail      = apigen.ConfigDetail
	SecretSummary     = apigen.SecretSummary
	LogChunk          = apigen.LogChunk
	DiskEntry         = apigen.Entry
	ContainerMount    = apigen.Mount
)

func hostInfoFrom(node map[string]any) HostInfo {
	return HostInfo{
		Hostname:          text(node, "Name"),
		DockerVersion:     text(node, "ServerVersion"),
		Os:                text(node, "OperatingSystem"),
		OsType:            text(node, "OSType"),
		OsVersion:         text(node, "OSVersion"),
		KernelVersion:     text(node, "KernelVersion"),
		Architecture:      text(node, "Architecture"),
		Cpus:              intAt(node, "NCPU"),
		MemoryBytes:       int64At(node, "MemTotal"),
		DockerRootDir:     text(node, "DockerRootDir"),
		StorageDriver:     text(node, "Driver"),
		CgroupDriver:      text(node, "CgroupDriver"),
		CgroupVersion:     text(node, "CgroupVersion"),
		LoggingDriver:     text(node, "LoggingDriver"),
		Containers:        intAt(node, "Containers"),
		ContainersRunning: intAt(node, "ContainersRunning"),
		ContainersPaused:  intAt(node, "ContainersPaused"),
		ContainersStopped: intAt(node, "ContainersStopped"),
		Images:            intAt(node, "Images"),
		Warnings:          strSlice(node, "Warnings"),
	}
}

func diskUsageFrom(rows []map[string]any) DiskUsage {
	entries := make([]DiskEntry, 0, len(rows))
	var reclaimable int64
	for _, r := range rows {
		e := DiskEntry{
			Type:        text(r, "Type"),
			TotalCount:  text(r, "TotalCount"),
			Active:      text(r, "Active"),
			Size:        text(r, "Size"),
			Reclaimable: text(r, "Reclaimable"),
		}
		entries = append(entries, e)
		reclaimable += HumanSizeToBytes(e.Reclaimable)
	}
	bytesOf := func(kind string) int64 {
		for _, e := range entries {
			if e.Type != nil && strings.EqualFold(*e.Type, kind) {
				return HumanSizeToBytes(e.Size)
			}
		}
		return 0
	}
	return DiskUsage{
		ImagesBytes:      bytesOf("images"),
		ContainersBytes:  bytesOf("containers"),
		VolumesBytes:     bytesOf("local volumes"),
		BuildCacheBytes:  bytesOf("build cache"),
		ReclaimableBytes: reclaimable,
		Entries:          entries,
	}
}

func swarmInfoFrom(info map[string]any) SwarmInfo {
	sw := at(info, "Swarm")
	return SwarmInfo{
		State:            textAt(sw, "LocalNodeState"),
		NodeID:           textAt(sw, "NodeID"),
		NodeAddress:      textAt(sw, "NodeAddr"),
		ControlAvailable: boolAt(sw, "ControlAvailable"),
		Managers:         intAt(sw, "Managers"),
		Nodes:            intAt(sw, "Nodes"),
		ClusterID:        textAt(sw, "Cluster", "ID"),
		Error:            textAt(sw, "Error"),
	}
}

func nodeSummaryFrom(node map[string]any) NodeSummary {
	ms := text(node, "ManagerStatus")
	role := "worker"
	if ms != nil && strings.TrimSpace(*ms) != "" {
		role = "manager"
	}
	return NodeSummary{
		ID:            text(node, "ID"),
		Hostname:      text(node, "Hostname"),
		Role:          role,
		Status:        text(node, "Status"),
		Availability:  text(node, "Availability"),
		ManagerStatus: ms,
		EngineVersion: text(node, "EngineVersion"),
		Address:       nil,
		Self:          boolAt(node, "Self"),
	}
}

func capitalise(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	v := strings.ToUpper((*s)[:1]) + (*s)[1:]
	return &v
}

func nodeDetailFrom(node map[string]any, self bool) NodeDetail {
	var ms *string
	if mgr := at(node, "ManagerStatus"); mgr != nil {
		if boolAt(mgr, "Leader") {
			l := "Leader"
			ms = &l
		} else {
			ms = capitalise(textAt(mgr, "Reachability"))
		}
	}
	return NodeDetail{
		ID:            text(node, "ID"),
		Hostname:      textAt(node, "Description", "Hostname"),
		Role:          textAt(node, "Spec", "Role"),
		Status:        capitalise(textAt(node, "Status", "State")),
		Availability:  capitalise(textAt(node, "Spec", "Availability")),
		ManagerStatus: ms,
		EngineVersion: textAt(node, "Description", "Engine", "EngineVersion"),
		Address:       textAt(node, "Status", "Addr"),
		Os:            textAt(node, "Description", "Platform", "OS"),
		Architecture:  textAt(node, "Description", "Platform", "Architecture"),
		Cpus:          float64(int64At(node, "Description", "Resources", "NanoCPUs")) / 1_000_000_000.0,
		MemoryBytes:   int64At(node, "Description", "Resources", "MemoryBytes"),
		Labels:        strMap(node, "Spec", "Labels"),
		CreatedAt:     text(node, "CreatedAt"),
		UpdatedAt:     text(node, "UpdatedAt"),
		Self:          self,
	}
}

func containerSummaryFrom(node map[string]any) ContainerSummary {
	return ContainerSummary{
		ID:         text(node, "ID"),
		Name:       text(node, "Names"),
		Image:      text(node, "Image"),
		State:      text(node, "State"),
		Status:     text(node, "Status"),
		Health:     text(node, "HealthStatus"),
		Command:    text(node, "Command"),
		CreatedAt:  text(node, "CreatedAt"),
		RunningFor: text(node, "RunningFor"),
		Ports:      text(node, "Ports"),
		Networks:   text(node, "Networks"),
		Size:       text(node, "Size"),
	}
}

func containerDetailFrom(node map[string]any) ContainerDetail {
	state := at(node, "State")
	cfg := at(node, "Config")
	host := at(node, "HostConfig")
	cmd := []string{}
	if p := text(node, "Path"); p != nil {
		cmd = append(cmd, *p)
	}
	cmd = append(cmd, strSlice(node, "Args")...)
	rawMounts := nodeSlice(node, "Mounts")
	mounts := make([]ContainerMount, 0, len(rawMounts))
	for _, m := range rawMounts {
		src := text(m, "Name")
		if src == nil {
			src = text(m, "Source")
		}
		mounts = append(mounts, ContainerMount{
			Type:        text(m, "Type"),
			Source:      src,
			Destination: text(m, "Destination"),
			Mode:        text(m, "Mode"),
			Writable:    boolAt(m, "RW"),
		})
	}
	bindings := []NetworkBinding{}
	if nets, ok := at(node, "NetworkSettings", "Networks").(map[string]any); ok {
		keys := make([]string, 0, len(nets))
		for k := range nets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			bindings = append(bindings, NetworkBinding{
				Name:      k,
				IPAddress: textAt(nets[k], "IPAddress"),
			})
		}
	}
	name := text(node, "Name")
	if name != nil && strings.HasPrefix(*name, "/") {
		trimmed := (*name)[1:]
		name = &trimmed
	}
	return ContainerDetail{
		ID:             text(node, "Id"),
		Name:           name,
		Image:          textAt(cfg, "Image"),
		ImageID:        text(node, "Image"),
		State:          textAt(state, "Status"),
		Running:        boolAt(state, "Running"),
		Health:         textAt(state, "Health", "Status"),
		ExitCode:       intAt(state, "ExitCode"),
		CreatedAt:      text(node, "Created"),
		StartedAt:      textAt(state, "StartedAt"),
		FinishedAt:     textAt(state, "FinishedAt"),
		RestartCount:   intAt(node, "RestartCount"),
		Command:        cmd,
		User:           textAt(cfg, "User"),
		Labels:         strMap(cfg, "Labels"),
		EnvKeys:        envKeys(cfg, "Env"),
		Mounts:         mounts,
		Networks:       bindings,
		RestartPolicy:  textAt(host, "RestartPolicy", "Name"),
		MemoryBytes:    int64At(host, "Memory"),
		PidsLimit:      int64At(host, "PidsLimit"),
		OomScoreAdj:    intAt(host, "OomScoreAdj"),
		Privileged:     boolAt(host, "Privileged"),
		ReadOnlyRootfs: boolAt(host, "ReadonlyRootfs"),
		CapAdd:         strSlice(host, "CapAdd"),
		CapDrop:        strSlice(host, "CapDrop"),
	}
}

func imageSummaryFrom(node map[string]any) ImageSummary {
	sz := text(node, "Size")
	return ImageSummary{
		ID:           text(node, "ID"),
		Repository:   text(node, "Repository"),
		Tag:          text(node, "Tag"),
		Digest:       text(node, "Digest"),
		Size:         sz,
		SizeBytes:    HumanSizeToBytes(sz),
		CreatedAt:    text(node, "CreatedAt"),
		CreatedSince: text(node, "CreatedSince"),
		Containers:   text(node, "Containers"),
	}
}

func volumeSummaryFrom(node map[string]any, dangling map[string]struct{}) VolumeSummary {
	name := text(node, "Name")
	_, unused := dangling[strVal(name)]
	return VolumeSummary{
		Name:       name,
		Driver:     text(node, "Driver"),
		Scope:      text(node, "Scope"),
		Mountpoint: text(node, "Mountpoint"),
		CreatedAt:  nil,
		Labels:     labelColumn(text(node, "Labels")),
		Unused:     name != nil && unused,
	}
}

func networkSummaryFrom(node map[string]any) NetworkSummary {
	return NetworkSummary{
		ID:        text(node, "ID"),
		Name:      text(node, "Name"),
		Driver:    text(node, "Driver"),
		Scope:     text(node, "Scope"),
		Internal:  strings.EqualFold(strVal(text(node, "Internal")), "true"),
		Ipv6:      strings.EqualFold(strVal(text(node, "IPv6")), "true"),
		CreatedAt: text(node, "CreatedAt"),
		Labels:    labelColumn(text(node, "Labels")),
	}
}

func taskSummaryFrom(node map[string]any) TaskSummary {
	name := text(node, "Name")
	var slot *int32
	if name != nil {
		if dot := strings.LastIndexByte(*name, '.'); dot >= 0 {
			if n, err := strconv.Atoi((*name)[dot+1:]); err == nil {
				v := int32(n)
				slot = &v
			}
		}
	}
	return TaskSummary{
		ID:           text(node, "ID"),
		Name:         name,
		Slot:         slot,
		NodeID:       nil,
		NodeHostname: text(node, "Node"),
		State:        text(node, "CurrentState"),
		DesiredState: text(node, "DesiredState"),
		Error:        text(node, "Error"),
		Image:        text(node, "Image"),
		UpdatedAt:    nil,
	}
}

func isRunning(t TaskSummary) bool {
	return t.State != nil && strings.HasPrefix(*t.State, "Running")
}

func serviceSummaryFrom(node map[string]any) ServiceSummary {
	return ServiceSummary{
		ID:        text(node, "ID"),
		Name:      text(node, "Name"),
		Mode:      text(node, "Mode"),
		Replicas:  text(node, "Replicas"),
		Image:     text(node, "Image"),
		Ports:     text(node, "Ports"),
		UpdatedAt: nil,
	}
}

func serviceDetailFrom(node map[string]any, tasks []TaskSummary) ServiceDetail {
	spec := at(node, "Spec")
	container := at(spec, "TaskTemplate", "ContainerSpec")
	global := at(spec, "Mode", "Global") != nil
	running := 0
	for _, t := range tasks {
		if isRunning(t) {
			running++
		}
	}
	desired := intAt(spec, "Mode", "Replicated", "Replicas")
	mode := "replicated"
	replicas := fmt.Sprintf("%d/%d", running, desired)
	if global {
		mode = "global"
		replicas = fmt.Sprintf("%d/%d", running, len(tasks))
	}
	rawVips := nodeSlice(node, "Endpoint", "VirtualIPs")
	nets := make([]NetworkAttachment, 0, len(rawVips))
	for _, vip := range rawVips {
		nets = append(nets, NetworkAttachment{
			NetworkID: text(vip, "NetworkID"),
			Address:   text(vip, "Addr"),
		})
	}
	rawMounts := nodeSlice(container, "Mounts")
	mounts := make([]ServiceMount, 0, len(rawMounts))
	for _, m := range rawMounts {
		mounts = append(mounts, ServiceMount{
			Type:     text(m, "Type"),
			Source:   text(m, "Source"),
			Target:   text(m, "Target"),
			ReadOnly: boolAt(m, "ReadOnly"),
		})
	}
	rawPorts := nodeSlice(node, "Endpoint", "Ports")
	var ports *string
	if len(rawPorts) > 0 {
		parts := make([]string, 0, len(rawPorts))
		for _, p := range rawPorts {
			parts = append(parts, fmt.Sprintf("*:%d->%d/%s",
				intAt(p, "PublishedPort"), intAt(p, "TargetPort"), strVal(text(p, "Protocol"))))
		}
		joined := strings.Join(parts, ", ")
		ports = &joined
	}
	return ServiceDetail{
		ID:                  text(node, "ID"),
		Name:                textAt(spec, "Name"),
		Image:               textAt(container, "Image"),
		Mode:                mode,
		Replicas:            replicas,
		Ports:               ports,
		CreatedAt:           text(node, "CreatedAt"),
		UpdatedAt:           text(node, "UpdatedAt"),
		Labels:              strMap(spec, "Labels"),
		EnvKeys:             envKeys(container, "Env"),
		Networks:            nets,
		Mounts:              mounts,
		UpdateOrder:         textAt(spec, "UpdateConfig", "Order"),
		UpdateParallelism:   intAt(spec, "UpdateConfig", "Parallelism"),
		UpdateFailureAction: textAt(spec, "UpdateConfig", "FailureAction"),
		RestartCondition:    textAt(spec, "TaskTemplate", "RestartPolicy", "Condition"),
		Healthcheck:         strSlice(container, "Healthcheck", "Test"),
		Tasks:               tasks,
	}
}

func configSummaryFrom(node map[string]any) ConfigSummary {
	return ConfigSummary{
		ID:        text(node, "ID"),
		Name:      text(node, "Name"),
		CreatedAt: asWritten(text(node, "CreatedAt")),
		UpdatedAt: asWritten(text(node, "UpdatedAt")),
		Labels:    strMap(node, "Labels"),
	}
}

func configDetailFrom(node map[string]any) ConfigDetail {
	encoded := textAt(node, "Spec", "Data")
	decoded := ""
	binary := false
	if encoded != nil && strings.TrimSpace(*encoded) != "" {
		raw, err := base64.StdEncoding.DecodeString(*encoded)
		if err != nil {
			binary = true
		} else if !utf8.Valid(raw) {
			binary = true
		} else {
			decoded = string(raw)
		}
	}
	return ConfigDetail{
		ID:        text(node, "ID"),
		Name:      textAt(node, "Spec", "Name"),
		CreatedAt: text(node, "CreatedAt"),
		UpdatedAt: text(node, "UpdatedAt"),
		Labels:    strMap(node, "Spec", "Labels"),
		Data:      decoded,
		Binary:    binary,
	}
}

func secretSummaryFrom(node map[string]any, services []map[string]any) SecretSummary {
	id := text(node, "ID")
	name := text(node, "Name")
	usersSet := map[string]struct{}{}
	for _, svc := range services {
		svcName := text(svc, "name")
		if svcName == nil {
			continue
		}
		for _, ref := range nodeSlice(svc, "secrets") {
			sid := strVal(text(ref, "SecretID"))
			sname := strVal(text(ref, "SecretName"))
			matched := false
			if sid != "" {
				matched = id != nil && sid == *id
			} else if sname != "" {
				matched = name != nil && sname == *name
			}
			if matched {
				usersSet[*svcName] = struct{}{}
				break
			}
		}
	}
	usedBy := make([]string, 0, len(usersSet))
	for u := range usersSet {
		usedBy = append(usedBy, u)
	}
	sort.Strings(usedBy)
	return SecretSummary{
		ID:        id,
		Name:      name,
		Driver:    text(node, "Driver"),
		CreatedAt: asWritten(text(node, "CreatedAt")),
		UpdatedAt: asWritten(text(node, "UpdatedAt")),
		Labels:    strMap(node, "Labels"),
		UsedBy:    usedBy,
	}
}

// Identity is what docker says a container is, never what its caller called it. Labels and mounts are
// fixed when a container is created. The zero value is a container nothing is known about.
type Identity struct {
	Labels     map[string]string `json:"labels"`
	Mounts     []Mount           `json:"mounts"`
	Privileged bool              `json:"privileged"`
	PidMode    string            `json:"pidMode"`
}

// Mount is one mount of a container, as docker inspect prints it.
type Mount struct {
	Type   string
	Source string
}

// ContainerTarget is the verified canonical container target for exec terminals.
type ContainerTarget struct {
	ID       string
	Name     string
	Running  bool
	Identity Identity
}

// --- Readers ---

const (
	LocalAlias = "local"

	// The last field is Identity's. One inspect answers it with the id, so both are the same container's.
	probeFormat = `{{.Id}}|{{.State.Running}}|{{.Name}}|{"labels":{{json .Config.Labels}},"mounts":{{json .Mounts}},"privileged":{{json .HostConfig.Privileged}},"pidMode":{{json .HostConfig.PidMode}}}`
	idOnly      = "{{.ID}}"
	secretUsage = `{"name":{{json .Spec.Name}},"secrets":{{json .Spec.TaskTemplate.ContainerSpec.Secrets}}}`
	secretRow   = `{"ID":{{json .ID}},"Name":{{json .Spec.Name}},"Driver":{{if .Spec.Driver}}{{json .Spec.Driver.Name}}{{else}}""{{end}},"CreatedAt":{{json .CreatedAt}},"UpdatedAt":{{json .UpdatedAt}},"Labels":{{json .Spec.Labels}}}`
	configRow   = `{"ID":{{json .ID}},"Name":{{json .Spec.Name}},"CreatedAt":{{json .CreatedAt}},"UpdatedAt":{{json .UpdatedAt}},"Labels":{{json .Spec.Labels}}}`
)

// Reader provides Host, Node, and Swarm read operations over dockercli.CLI.
type Reader struct {
	docker      *dockercli.CLI
	maxTail     int
	maxLogChars int
}

// New creates a Reader with the given log bounds.
func New(docker *dockercli.CLI, maxTail, maxLogChars int) *Reader {
	if maxTail <= 0 {
		maxTail = 5000
	}
	if maxLogChars <= 0 {
		maxLogChars = 1048576
	}
	return &Reader{
		docker:      docker,
		maxTail:     maxTail,
		maxLogChars: maxLogChars,
	}
}

func (r *Reader) Info(ctx context.Context) (map[string]any, error) {
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "info", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, syserr.ServiceUnavailable(syserr.DockerUnavailable, "docker printed no info document")
	}
	return rows[0], nil
}

func (r *Reader) Host(ctx context.Context) (HostInfo, error) {
	info, err := r.Info(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	return hostInfoFrom(info), nil
}

func (r *Reader) Usage(ctx context.Context) (DiskUsage, error) {
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "system", "df", "--format", dockercli.JSONLines})
	if err != nil {
		return DiskUsage{}, err
	}
	return diskUsageFrom(rows), nil
}

func (r *Reader) Swarm(ctx context.Context) (SwarmInfo, error) {
	info, err := r.Info(ctx)
	if err != nil {
		return SwarmInfo{}, err
	}
	return swarmInfoFrom(info), nil
}

func (r *Reader) Overview(ctx context.Context) (Overview, error) {
	info, err := r.Info(ctx)
	if err != nil {
		return Overview{}, err
	}
	usage, err := r.Usage(ctx)
	if err != nil {
		return Overview{}, err
	}
	return Overview{
		Host:  hostInfoFrom(info),
		Usage: usage,
		Swarm: swarmInfoFrom(info),
	}, nil
}

func (r *Reader) LocalNodeID(ctx context.Context) (string, error) {
	info, err := r.Info(ctx)
	if err != nil {
		return "", err
	}
	sw := swarmInfoFrom(info)
	if sw.NodeID == nil {
		return "", nil
	}
	return strings.TrimSpace(*sw.NodeID), nil
}

// RequireLocal refuses a node other than the one this service runs on. nodeID is "local", the
// node's hostname or its id.
func (r *Reader) RequireLocal(ctx context.Context, nodeID string) error {
	if strings.EqualFold(nodeID, LocalAlias) {
		return nil
	}
	info, err := r.Info(ctx)
	if err != nil {
		return err
	}
	local, hostname := strVal(swarmInfoFrom(info).NodeID), strVal(text(info, "Name"))
	if nodeID != "" && (nodeID == strings.TrimSpace(local) || strings.EqualFold(nodeID, hostname)) {
		return nil
	}
	return syserr.Conflict(syserr.NodeRemote, "only the local node is reachable in this version")
}

func (r *Reader) Containers(ctx context.Context, nodeID string, all bool) ([]ContainerSummary, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return nil, err
	}
	argv := []string{r.docker.Binary(), "ps", "--no-trunc"}
	if all {
		argv = append(argv, "-a")
	}
	argv = append(argv, "--format", dockercli.JSONLines)
	rows, err := r.docker.JSONLines(ctx, argv)
	if err != nil {
		return nil, err
	}
	out := make([]ContainerSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, containerSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Container(ctx context.Context, nodeID, ref string) (ContainerDetail, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return ContainerDetail{}, err
	}
	if err := dockercli.RequireContainerRef(ref); err != nil {
		return ContainerDetail{}, err
	}
	argv := []string{r.docker.Binary(), "container", "inspect", "--", ref}
	res := r.docker.Attempt(ctx, argv, 0)
	if !res.OK() {
		if saysNoSuchContainer(res.Output) {
			return ContainerDetail{}, syserr.NotFound("no such container: " + ref)
		}
		return ContainerDetail{}, r.docker.Unavailable(argv, res)
	}
	rows, err := r.docker.ParseArray(argv, res.Output)
	if err != nil {
		return ContainerDetail{}, err
	}
	if len(rows) == 0 {
		return ContainerDetail{}, syserr.NotFound("no such container: " + ref)
	}
	return containerDetailFrom(rows[0]), nil
}

func (r *Reader) Logs(ctx context.Context, nodeID, ref string, tail int) (LogChunk, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return LogChunk{}, err
	}
	if err := dockercli.RequireContainerRef(ref); err != nil {
		return LogChunk{}, err
	}
	bounded, err := dockercli.RequireTail(tail, r.maxTail)
	if err != nil {
		return LogChunk{}, err
	}
	argv := []string{r.docker.Binary(), "logs", "--tail", strconv.Itoa(bounded), "--", ref}
	res := r.docker.Attempt(ctx, argv, r.maxLogChars)
	if !res.OK() {
		if saysNoSuchContainer(res.Output) {
			return LogChunk{}, syserr.NotFound("no such container: " + ref)
		}
		return LogChunk{}, r.docker.Unavailable(argv, res)
	}
	return LogChunk{Text: res.Output, Truncated: res.Truncated}, nil
}

func (r *Reader) Images(ctx context.Context, nodeID string) ([]ImageSummary, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return nil, err
	}
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "image", "ls", "--no-trunc", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	out := make([]ImageSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, imageSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Volumes(ctx context.Context, nodeID string) ([]VolumeSummary, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return nil, err
	}
	danglingOut, err := r.docker.Run(ctx, []string{r.docker.Binary(), "volume", "ls", "-q", "--filter", "dangling=true"})
	if err != nil {
		return nil, err
	}
	dangling := map[string]struct{}{}
	for _, line := range strings.Split(danglingOut, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			dangling[t] = struct{}{}
		}
	}
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "volume", "ls", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	out := make([]VolumeSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, volumeSummaryFrom(row, dangling))
	}
	return out, nil
}

func (r *Reader) Networks(ctx context.Context, nodeID string) ([]NetworkSummary, error) {
	if err := r.RequireLocal(ctx, nodeID); err != nil {
		return nil, err
	}
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "network", "ls", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	out := make([]NetworkSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, networkSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) RequireRunningContainer(ctx context.Context, ref string) (ContainerTarget, error) {
	if err := dockercli.RequireContainerRef(ref); err != nil {
		return ContainerTarget{}, err
	}
	argv := []string{r.docker.Binary(), "container", "inspect", "--format", probeFormat, "--", ref}
	res := r.docker.Attempt(ctx, argv, 0)
	if !res.OK() {
		if saysNoSuchContainer(res.Output) {
			return ContainerTarget{}, syserr.NotFound("no such container: " + ref)
		}
		return ContainerTarget{}, r.docker.Unavailable(argv, res)
	}
	parts := strings.SplitN(strings.TrimSpace(res.Output), "|", 4)
	if len(parts) < 3 {
		return ContainerTarget{}, syserr.NotFound("no such container: " + ref)
	}
	id, err := dockercli.RequireFullID(strings.TrimSpace(parts[0]))
	if err != nil {
		return ContainerTarget{}, err
	}
	running := strings.EqualFold(strings.TrimSpace(parts[1]), "true")
	name := strings.TrimPrefix(strings.TrimSpace(parts[2]), "/")
	if !running {
		return ContainerTarget{}, syserr.Conflict("", "container "+name+" is not running")
	}
	target := ContainerTarget{ID: id, Name: name, Running: true}
	if len(parts) == 4 {
		var identity Identity
		if json.Unmarshal([]byte(parts[3]), &identity) == nil {
			target.Identity = identity
		}
	}
	return target, nil
}

func (r *Reader) Nodes(ctx context.Context) ([]NodeSummary, error) {
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "node", "ls", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	out := make([]NodeSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, nodeSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Node(ctx context.Context, ref string) (NodeDetail, error) {
	if err := dockercli.RequireSwarmRef("node", ref); err != nil {
		return NodeDetail{}, err
	}
	argv := []string{r.docker.Binary(), "node", "inspect", ref}
	node, err := r.inspectOne(ctx, argv, "node", ref)
	if err != nil {
		return NodeDetail{}, err
	}
	local, err := r.LocalNodeID(ctx)
	if err != nil {
		return NodeDetail{}, err
	}
	self := local != "" && local == strVal(text(node, "ID"))
	return nodeDetailFrom(node, self), nil
}

func (r *Reader) NodeTasks(ctx context.Context, ref string) ([]TaskSummary, error) {
	if err := dockercli.RequireSwarmRef("node", ref); err != nil {
		return nil, err
	}
	argv := []string{r.docker.Binary(), "node", "ps", "--no-trunc", "--format", dockercli.JSONLines, ref}
	outStr, err := r.answered(ctx, argv, "node", ref)
	if err != nil {
		return nil, err
	}
	rows, err := r.docker.ParseLines(argv, outStr)
	if err != nil {
		return nil, err
	}
	out := make([]TaskSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, taskSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Services(ctx context.Context) ([]ServiceSummary, error) {
	rows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "service", "ls", "--format", dockercli.JSONLines})
	if err != nil {
		return nil, err
	}
	out := make([]ServiceSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, serviceSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Service(ctx context.Context, ref string) (ServiceDetail, error) {
	if err := dockercli.RequireSwarmRef("service", ref); err != nil {
		return ServiceDetail{}, err
	}
	node, err := r.inspectOne(ctx, []string{r.docker.Binary(), "service", "inspect", ref}, "service", ref)
	if err != nil {
		return ServiceDetail{}, err
	}
	taskRows, err := r.docker.JSONLines(ctx, []string{r.docker.Binary(), "service", "ps", ref, "--no-trunc", "--format", dockercli.JSONLines})
	if err != nil {
		return ServiceDetail{}, err
	}
	tasks := make([]TaskSummary, 0, len(taskRows))
	for _, row := range taskRows {
		tasks = append(tasks, taskSummaryFrom(row))
	}
	return serviceDetailFrom(node, tasks), nil
}

func (r *Reader) Configs(ctx context.Context) ([]ConfigSummary, error) {
	rows, err := r.lsInspectRows(
		ctx,
		[]string{r.docker.Binary(), "config", "ls", "--format", idOnly},
		func(ids []string) []string {
			argv := []string{r.docker.Binary(), "config", "inspect", "--format", configRow}
			return append(argv, ids...)
		},
	)
	if err != nil {
		return nil, err
	}
	out := make([]ConfigSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, configSummaryFrom(row))
	}
	return out, nil
}

func (r *Reader) Config(ctx context.Context, ref string) (ConfigDetail, error) {
	if err := dockercli.RequireSwarmRef("config", ref); err != nil {
		return ConfigDetail{}, err
	}
	node, err := r.inspectOne(ctx, []string{r.docker.Binary(), "config", "inspect", ref}, "config", ref)
	if err != nil {
		return ConfigDetail{}, err
	}
	return configDetailFrom(node), nil
}

func (r *Reader) Secrets(ctx context.Context) ([]SecretSummary, error) {
	rows, err := r.lsInspectRows(
		ctx,
		[]string{r.docker.Binary(), "secret", "ls", "--format", idOnly},
		func(ids []string) []string {
			argv := []string{r.docker.Binary(), "secret", "inspect", "--format", secretRow}
			return append(argv, ids...)
		},
	)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []SecretSummary{}, nil
	}
	usage, err := r.lsInspectRows(
		ctx,
		[]string{r.docker.Binary(), "service", "ls", "-q"},
		func(ids []string) []string {
			argv := []string{r.docker.Binary(), "service", "inspect", "--format", secretUsage}
			return append(argv, ids...)
		},
	)
	if err != nil {
		return nil, err
	}
	out := make([]SecretSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, secretSummaryFrom(row, usage))
	}
	return out, nil
}

func (r *Reader) lsInspectRows(ctx context.Context, lsArgv []string, inspectFn func([]string) []string) ([]map[string]any, error) {
	for attempt := 0; attempt < 2; attempt++ {
		last := attempt == 1
		listed := r.docker.Attempt(ctx, lsArgv, 0)
		if !listed.OK() {
			if last || listed.TimedOut {
				return nil, r.docker.Unavailable(lsArgv, listed)
			}
			continue
		}
		var ids []string
		for _, line := range strings.Split(listed.Output, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				ids = append(ids, t)
			}
		}
		if len(ids) == 0 {
			return []map[string]any{}, nil
		}
		inspectArgv := inspectFn(ids)
		inspected := r.docker.Attempt(ctx, inspectArgv, 0)
		if !inspected.OK() {
			if last || inspected.TimedOut {
				return nil, r.docker.Unavailable(inspectArgv, inspected)
			}
			continue
		}
		rows, err := r.docker.ParseLines(inspectArgv, inspected.Output)
		if err != nil {
			return nil, err
		}
		sort.SliceStable(rows, func(i, j int) bool {
			return strVal(text(rows[i], "Name")) < strVal(text(rows[j], "Name"))
		})
		return rows, nil
	}
	return []map[string]any{}, nil
}

func (r *Reader) inspectOne(ctx context.Context, argv []string, kind, ref string) (map[string]any, error) {
	outStr, err := r.answered(ctx, argv, kind, ref)
	if err != nil {
		return nil, err
	}
	rows, err := r.docker.ParseArray(argv, outStr)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, syserr.NotFound("no such " + kind + ": " + ref)
	}
	return rows[0], nil
}

func (r *Reader) answered(ctx context.Context, argv []string, kind, ref string) (string, error) {
	res := r.docker.Attempt(ctx, argv, 0)
	if !res.OK() {
		lower := strings.ToLower(res.Output)
		if strings.Contains(lower, "no such") || strings.Contains(lower, "not found") {
			return "", syserr.NotFound("no such " + kind + ": " + ref)
		}
		return "", r.docker.Unavailable(argv, res)
	}
	return res.Output, nil
}

func saysNoSuchContainer(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "no such container") || strings.Contains(lower, "no such object")
}
