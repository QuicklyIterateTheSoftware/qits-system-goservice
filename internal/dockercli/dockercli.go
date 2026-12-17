// Package dockercli wraps the local docker CLI binary with strict timeouts,
// input validation (CallerValues), and boot-time registry credential setup.
package dockercli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// JSONLines is the Go template docker uses to emit one JSON object per line.
const JSONLines = "{{json .}}"

var (
	containerRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	fullIDPattern       = regexp.MustCompile(`^[a-f0-9]{12,64}$`)
	swarmRefPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// RequireContainerRef validates a container name or id against flag/shell injection.
func RequireContainerRef(ref string) error {
	if !containerRefPattern.MatchString(ref) {
		return syserr.BadRequest("invalid container reference: " + ref)
	}
	return nil
}

// RequireFullID validates a canonical hex container ID from docker inspect.
func RequireFullID(id string) (string, error) {
	if !fullIDPattern.MatchString(id) {
		return "", syserr.BadRequest("invalid container id: " + id)
	}
	return id, nil
}

// RequireSwarmRef validates a swarm node/service/config name or id.
func RequireSwarmRef(kind, ref string) error {
	if !swarmRefPattern.MatchString(ref) {
		return syserr.BadRequest("invalid " + kind + " reference: " + ref)
	}
	return nil
}

// RequireTail validates and clamps a log tail count.
func RequireTail(tail, maxTail int) (int, error) {
	if tail <= 0 {
		return 0, syserr.BadRequest("tail must be positive")
	}
	if maxTail > 0 && tail > maxTail {
		return maxTail, nil
	}
	return tail, nil
}

// Result is the outcome of one docker subprocess invocation.
type Result struct {
	ExitCode  int
	Output    string
	TimedOut  bool
	Truncated bool
	Err       error
}

// OK reports whether the command exited 0 without timing out.
func (r Result) OK() bool {
	return !r.TimedOut && r.Err == nil && r.ExitCode == 0
}

// CLI runs local docker commands with a bounded timeout and optional DOCKER_CONFIG dir.
type CLI struct {
	binary       string
	timeout      time.Duration
	mu           sync.RWMutex
	dockerConfig string
	log          *slog.Logger
}

// New constructs a CLI using binary and timeout.
func New(binary string, timeout time.Duration, log *slog.Logger) *CLI {
	if strings.TrimSpace(binary) == "" {
		binary = "docker"
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &CLI{
		binary:  binary,
		timeout: timeout,
		log:     log,
	}
}

// Binary returns the configured docker executable path.
func (c *CLI) Binary() string { return c.binary }

// Timeout returns the configured per-command timeout.
func (c *CLI) Timeout() time.Duration { return c.timeout }

// SetDockerConfig sets the DOCKER_CONFIG directory passed to child processes.
func (c *CLI) SetDockerConfig(dir string) {
	c.mu.Lock()
	c.dockerConfig = dir
	c.mu.Unlock()
}

// DockerConfig returns the configured DOCKER_CONFIG directory (empty if inherited).
func (c *CLI) DockerConfig() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dockerConfig
}

// Env returns process environment with DOCKER_CONFIG set if configured.
func (c *CLI) Env() []string {
	env := os.Environ()
	if cfg := c.DockerConfig(); cfg != "" {
		env = append(env, "DOCKER_CONFIG="+cfg)
	}
	return env
}

// WriteCredentials writes a Docker config.json for the registry host in imageRepo
// when clientID and clientSecret are both non-empty (matching DockerCredentialWriter).
func (c *CLI) WriteCredentials(imageRepo, clientID, clientSecret string) error {
	if strings.TrimSpace(clientID) == "" || strings.TrimSpace(clientSecret) == "" {
		return nil
	}
	registry := registryHost(imageRepo)
	if registry == "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "qits-system-docker-*")
	if err != nil {
		return fmt.Errorf("create docker config dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("chmod docker config dir: %w", err)
	}
	auth := base64.StdEncoding.EncodeToString([]byte(clientID + ":" + clientSecret))
	doc := map[string]any{
		"auths": map[string]any{
			registry: map[string]string{
				"auth": auth,
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("write docker config.json: %w", err)
	}
	c.SetDockerConfig(dir)
	c.log.Info("wrote docker registry credentials", "registry", registry)
	return nil
}

func registryHost(imageRepo string) string {
	s := strings.TrimSpace(imageRepo)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Host
		}
	}
	first, _, _ := strings.Cut(s, "/")
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return first
	}
	return ""
}

// Attempt executes argv with c.timeout and optional tail byte/rune cap (0 = unlimited).
func (c *CLI) Attempt(ctx context.Context, argv []string, maxChars int) Result {
	if len(argv) == 0 {
		return Result{ExitCode: -1, Err: errors.New("empty argv")}
	}
	runCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Env = c.Env()
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	out := buf.String()
	truncated := false
	if maxChars > 0 && len(out) > maxChars {
		out = out[len(out)-maxChars:]
		truncated = true
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return Result{ExitCode: -1, Output: out, TimedOut: true, Truncated: truncated, Err: runCtx.Err()}
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return Result{ExitCode: exitErr.ExitCode(), Output: out, Truncated: truncated, Err: err}
		}
		return Result{ExitCode: -1, Output: out, Truncated: truncated, Err: err}
	}
	return Result{ExitCode: 0, Output: out, Truncated: truncated}
}

// Run executes argv and returns stdout/stderr or a 503 Unavailable error.
func (c *CLI) Run(ctx context.Context, argv []string) (string, error) {
	res := c.Attempt(ctx, argv, 0)
	if !res.OK() {
		return "", c.Unavailable(argv, res)
	}
	return res.Output, nil
}

// JSONLines runs argv and parses one JSON object per non-empty line.
func (c *CLI) JSONLines(ctx context.Context, argv []string) ([]map[string]any, error) {
	out, err := c.Run(ctx, argv)
	if err != nil {
		return nil, err
	}
	return c.ParseLines(argv, out)
}

// ParseLines parses newline-delimited JSON objects.
func (c *CLI) ParseLines(argv []string, out string) ([]map[string]any, error) {
	lines := strings.Split(out, "\n")
	rows := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			return nil, syserr.ServiceUnavailable(syserr.DockerUnavailable,
				fmt.Sprintf("docker printed non-JSON output for %s: %v", strings.Join(argv, " "), err))
		}
		rows = append(rows, obj)
	}
	return rows, nil
}

// ParseArray parses a JSON array printed by `docker ... inspect`.
func (c *CLI) ParseArray(argv []string, out string) ([]map[string]any, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return nil, nil
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, syserr.ServiceUnavailable(syserr.DockerUnavailable,
			fmt.Sprintf("docker printed non-JSON inspect output for %s: %v", strings.Join(argv, " "), err))
	}
	return rows, nil
}

// Unavailable converts a failed docker subprocess Result into a 503 syserr.Error.
func (c *CLI) Unavailable(argv []string, res Result) error {
	if res.TimedOut {
		return syserr.ServiceUnavailable(syserr.DockerUnavailable,
			fmt.Sprintf("docker timed out after %s: %s", c.timeout, strings.Join(argv, " ")))
	}
	msg := strings.TrimSpace(res.Output)
	if msg == "" && res.Err != nil {
		msg = res.Err.Error()
	}
	if msg == "" {
		msg = fmt.Sprintf("docker exited %d", res.ExitCode)
	}
	return syserr.ServiceUnavailable(syserr.DockerUnavailable, msg)
}
