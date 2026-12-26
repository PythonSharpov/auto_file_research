// Package runner is the only host process with Docker access. No Docker
// command, host path or environment variable is accepted over the wire.
package runner

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
	"github.com/google/uuid"
)

//go:embed adapter/*.py
var adapter embed.FS

var imageID = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
var projectID = regexp.MustCompile("^afr-[a-z0-9_-]+$")

type profile struct{ memory, pids, tmp, seconds int }

var normal = profile{256, 32, 16, 10}
var rules = profile{384, 32, 16, 15}
var build = profile{512, 64, 96, 120}

type docker struct{ project string }
type bounded struct {
	bytes.Buffer
	overflow bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := min(len(p), executor.MaxLog-b.Len())
	b.Buffer.Write(p[:n])
	b.overflow = b.overflow || n < len(p)
	return len(p), nil
}

// Do not promote bytes.Buffer.ReadFrom: io.Copy must pass through Write.
func (b *bounded) ReadFrom(r io.Reader) (int64, error) { return io.Copy(struct{ io.Writer }{b}, r) }

func command(ctx context.Context, args ...string) (string, error) {
	var buf bounded
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = &buf
	err := cmd.Run()
	if buf.overflow {
		return "", executor.ErrLimit
	}
	return strings.TrimSpace(buf.String()), err
}
func (d docker) args(name, dir, image, script string, p profile, install bool) []string {
	a := []string{"create", "--name", name, "--label", "afr.owner=" + d.project, "--label", "afr.expires=" + strconv.FormatInt(time.Now().Unix()+int64(p.seconds)+60, 10),
		"--network", "none", "--read-only", "--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--cgroupns", "private",
		"--memory", fmt.Sprint(p.memory) + "m", "--memory-swap", fmt.Sprint(p.memory) + "m", "--cpus", "1", "--pids-limit", fmt.Sprint(p.pids),
		"--tmpfs", fmt.Sprintf("/tmp:rw,noexec,nosuid,nodev,size=%dm,mode=1777", p.tmp),
		"--log-driver", "none", "--ulimit", "nofile=128:128", "--ulimit", "core=0", "--ipc", "none",
		"--mount", "type=bind,src=" + filepath.Join(dir, "input") + ",dst=/input,readonly", "--entrypoint", "/usr/local/bin/python"}
	if install {
		a = append(a, "--mount", "type=bind,src="+filepath.Join(dir, "site")+",dst=/site")
	}
	return append(a, image, "-IBS", "/input/boot.py", fmt.Sprint(p.memory), fmt.Sprint(p.pids), fmt.Sprint(p.tmp), script)
}

func (d docker) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	_, _ = command(ctx, "rm", "-f", name)
}

func (d docker) clean(ctx context.Context) error {
	ids, err := command(ctx, "ps", "-aq", "--filter", "label=afr.owner="+d.project)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(ids) {
		info, err := command(ctx, "inspect", "-f", `{{.Name}} {{index .Config.Labels "afr.expires"}}`, id)
		fields := strings.Fields(info)
		if err != nil || len(fields) != 2 || !strings.HasPrefix(fields[0], "/"+d.project+"-job-") {
			continue
		}
		suffix := strings.TrimPrefix(fields[0], "/"+d.project+"-job-")
		if job, err := uuid.Parse(suffix); err != nil || job.String() != suffix {
			continue
		}
		until, err := strconv.ParseInt(fields[1], 10, 64)
		if err == nil && until > 0 && until < time.Now().Unix() {
			d.remove(id)
		}
	}
	return nil
}

func setupDir(dir string) error {
	in := filepath.Join(dir, "input")
	if err := os.Mkdir(in, 0755); err != nil {
		return err
	}
	if err := os.Chmod(in, 0755); err != nil {
		return err
	}
	entries, err := adapter.ReadDir("adapter")
	if err != nil {
		return err
	}
	for _, e := range entries {
		data, err := adapter.ReadFile("adapter/" + e.Name())
		if err != nil {
			return err
		}
		if err = writeInput(dir, e.Name(), data); err != nil {
			return err
		}
	}
	return nil
}
func writeInput(dir, name string, b []byte) error {
	dst := filepath.Join(dir, "input", name)
	if err := os.WriteFile(dst, b, 0600); err != nil {
		return err
	}
	return os.Chmod(dst, 0444)
}

// Run the trusted bootstrap with a stricter PID cap than it expects.
// No user source or sample is present. Success here would mean that the
// in-container guard no longer detects an incorrect resource policy.
func (d docker) verifyGuard(parent context.Context, dir, image string) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	name := d.project + "-job-" + uuid.NewString()
	defer d.remove(name)
	args := d.args(name, dir, image, "probe.py", normal, false)
	for i, flag := range args {
		if flag == "--pids-limit" {
			args[i+1] = "16"
			break
		}
	}
	if _, err := command(ctx, args...); err != nil {
		return errors.New("guard test could not create container")
	}
	_, _ = command(ctx, "start", "-a", name)
	state, err := command(ctx, "inspect", "-f", "{{.State.ExitCode}}", name)
	if err != nil || state != "78" {
		return errors.New("isolation guard did not reject a mismatched PID limit")
	}
	return nil
}

func deadlineError(kind string) string {
	if kind == "yara" {
		return "yara_timeout"
	}
	return "timeout"
}
func budgetError(in executor.Input) string {
	if in.Original != nil {
		return "budget_limit"
	}
	return "output_limit"
}

// run streams stdout directly into the frame parser. An invalid frame stops
// the container even if the child is still filling its pipe.
func (d docker) run(parent context.Context, dir, image, script string, p profile, in executor.Input) executor.Output {
	fail := func(code string) executor.Output { return executor.Output{Error: code} }
	if !imageID.MatchString(image) || strings.Contains(dir, ",") {
		return fail("invalid_image")
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(p.seconds)*time.Second)
	defer cancel()
	name := d.project + "-job-" + uuid.NewString()
	defer d.remove(name)
	if _, err := command(ctx, d.args(name, dir, image, script, p, script == "install.py")...); err != nil {
		return fail("runner_unavailable")
	}
	cmd := exec.CommandContext(ctx, "docker", "start", "-a", name)
	var logs bounded
	cmd.Stderr = &logs
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return fail("runner_unavailable")
	}
	frame, children, readErr := executor.ReadFrames(stdout, dir, in.Budget)
	if readErr != nil {
		_ = stdout.Close()
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return fail(deadlineError(in.Kind))
	}
	state, err := command(ctx, "inspect", "-f", "{{.State.OOMKilled}} {{.State.ExitCode}}", name)
	if err != nil {
		return fail("runner_unavailable")
	}
	if strings.HasPrefix(state, "true ") {
		return fail("memory_limit")
	}
	if state == "false 78" {
		return fail("isolation_unavailable")
	}
	if errors.Is(readErr, executor.ErrLimit) {
		return fail(budgetError(in))
	}
	if errors.Is(readErr, executor.ErrManifestLimit) {
		return fail("output_limit")
	}
	if readErr != nil || waitErr != nil || state != "false 0" {
		return fail("invalid_result")
	}
	out := executor.Output{Line: frame.Line, Logs: strings.ToValidUTF8(strings.ReplaceAll(logs.String(), "\x00", ""), "?")}
	if frame.Line < 0 || frame.Line > executor.MaxContext || frame.Error != "" && len(frame.Payload) != 0 {
		return fail("invalid_result")
	}
	if frame.RuleID != "" {
		if in.Kind != "yara" || frame.Error != "yara_syntax" {
			return fail("invalid_result")
		}
		for _, r := range in.Rules {
			if r.ID == frame.RuleID {
				out.RuleID = r.ID
				break
			}
		}
		if out.RuleID == "" {
			return fail("invalid_result")
		}
	}
	if frame.Error != "" {
		switch frame.Error {
		case "budget_limit":
			return fail(budgetError(in))
		case "module_error", "invalid_signature", "invalid_result", "missing_run", "syntax_error", "invalid_zip", "output_limit", "memory_limit", "yara_syntax", "yara_timeout", "empty_rules", "build_failed":
			out.Error = frame.Error
			return out
		default:
			return fail("invalid_result")
		}
	}
	if len(children) > 0 && in.Kind != "action" && !strings.HasPrefix(in.Kind, "zip") {
		return fail("invalid_result")
	}
	switch {
	case script != "main.py":
		if len(children) > 0 || len(frame.Payload) == 0 {
			return fail("invalid_result")
		}
		out.Payload = frame.Payload
	case in.Kind == "yara":
		out.Payload, err = validateMatches(frame.Payload, in)
	case in.Metadata == nil:
		if string(frame.Payload) != "true" || len(children) > 0 {
			return fail("invalid_result")
		}
		out.Payload = frame.Payload
	case in.Kind == "condition":
		var route string
		route, err = executor.Condition(frame.Payload, in.Routes)
		if err == nil {
			out.Payload, err = json.Marshal(map[string]any{"route": route, "value": frame.Payload})
		}
	default:
		out.Payload, err = executor.VerifyBatch(frame.Payload, children, in.Budget)
		// Trial content never enters the permanent archive. For a graph step
		// the dispatcher will re-verify the bytes before it publishes them.
		if err == nil && in.Original == nil {
			err = executor.Publish(dir, filepath.Join(dir, "children"), children)
		}
	}
	if errors.Is(err, executor.ErrLimit) {
		return fail(budgetError(in))
	}
	if errors.Is(err, executor.ErrManifestLimit) {
		return fail("output_limit")
	}
	if err != nil {
		return fail("invalid_result")
	}
	return out
}
