package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
)

var (
	errMissingOriginal = errors.New("missing_original")
	errCorruptOriginal = errors.New("corrupt_original")
)

type client struct {
	docker
	url, key, yara, base, root string
	http                       *http.Client
}

func (c *client) post(ctx context.Context, path string, a executor.Assignment, body io.Reader) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, "POST", c.url+path, body)
	if err != nil {
		if closer, ok := body.(io.Closer); ok {
			_ = closer.Close()
		}
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.key)
	r.Header.Set("X-Kind", a.Kind)
	r.Header.Set("X-Job", a.Job)
	r.Header.Set("X-Ticket", a.Token)
	r.Header.Set("X-Attempt", strconv.Itoa(a.Attempt))
	res, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 && res.StatusCode != 204 {
		res.Body.Close()
		if path == "/input" && a.Kind == "yara_search" {
			switch res.StatusCode {
			case http.StatusNotFound:
				return nil, errMissingOriginal
			case http.StatusUnprocessableEntity:
				return nil, errCorruptOriginal
			}
		}
		return nil, errors.New("assignment rejected")
	}
	return res, nil
}
func (c *client) sample(ctx context.Context, dir string, a executor.Assignment) error {
	m := a.Input.Metadata
	if m == nil || m.Size < 0 || m.Size > executor.MaxBytes {
		return executor.ErrLimit
	}
	res, err := c.post(ctx, "/input", a, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	path := filepath.Join(dir, "input", "sample")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, h), io.LimitReader(res.Body, m.Size+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil || n != m.Size || fmt.Sprintf("%x", h.Sum(nil)) != m.SHA256 {
		return executor.ErrInvalid
	}
	return os.Chmod(path, 0444)
}
func (c *client) execute(ctx context.Context, dir string, a executor.Assignment) executor.Output {
	if setupDir(dir) != nil {
		return executor.Output{Error: "runner_unavailable"}
	}
	if a.Kind == "build" {
		return c.buildImage(ctx, dir, a.Input)
	}
	in := a.Input
	profile, image := normal, in.Image
	switch in.Kind {
	case "yara":
		profile, image = rules, c.yara
	case "zip", "zip_recursive":
		image = c.base
	case "condition", "action":
	default:
		return executor.Output{Error: "invalid_kind"}
	}
	limit := executor.MaxContext
	if a.Kind == "step" {
		limit = executor.MaxStepInput
		if in.Original == nil {
			return executor.Output{Error: "invalid_kind"}
		}
	}
	if a.Kind == "trial" || a.Kind == "step" || a.Kind == "yara_search" {
		if a.Kind == "yara_search" && in.Kind != "yara" {
			return executor.Output{Error: "invalid_kind"}
		}
		if err := c.sample(ctx, dir, a); err != nil {
			if err == errMissingOriginal || err == errCorruptOriginal {
				return executor.Output{Error: err.Error()}
			}
			return executor.Output{Error: "input_unavailable"}
		}
	} else if a.Kind != "validate" || in.Metadata != nil {
		return executor.Output{Error: "invalid_kind"}
	}
	in.Image = ""
	in.Child = false
	data, err := json.Marshal(in)
	if err != nil || len(data) > limit || writeInput(dir, "input.json", data) != nil {
		return executor.Output{Error: "context_limit"}
	}
	return c.run(ctx, dir, image, "main.py", profile, in)
}

func (c *client) once(ctx context.Context, lane string) error {
	res, err := c.post(ctx, "/next", executor.Assignment{Kind: lane}, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == 204 {
		return nil
	}
	var a executor.Assignment
	if json.NewDecoder(io.LimitReader(res.Body, executor.MaxStepInput+(1<<20))).Decode(&a) != nil || a.Schema != executor.Schema || a.Token == "" {
		return executor.ErrInvalid
	}
	job, cancel := context.WithTimeout(ctx, 9*time.Minute)
	defer cancel()
	start := time.Now()
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-job.Done():
				return
			case <-ticker.C:
				beat, end := context.WithTimeout(job, 5*time.Second)
				resp, err := c.post(beat, "/pulse", a, nil)
				if err != nil {
					end()
					cancel()
					return
				}
				resp.Body.Close()
				end()
			}
		}
	}()
	out := executor.Output{Error: "runner_unavailable"}
	dir, err := os.MkdirTemp(c.root, "attempt-")
	if err == nil {
		defer os.RemoveAll(dir)
		out = c.execute(job, dir, a)
	}
	if job.Err() != nil {
		return job.Err()
	}
	out.Duration = time.Since(start).Milliseconds()
	out.Schema = executor.Schema
	out.Attempt = a.Attempt
	var body io.Reader
	if a.Kind == "yara_search" {
		out.Logs = ""
	}
	if a.Kind == "step" {
		body, err = executor.StepReply(dir, a.Input.Kind, out)
		if err != nil {
			return err
		}
	} else {
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	res, err = c.post(job, "/complete", a, body)
	if err == nil {
		res.Body.Close()
	}
	return err
}
func Run(ctx context.Context) error {
	project, key := os.Getenv("AFR_PROJECT"), os.Getenv("AFR_RUNNER_SECRET")
	_ = os.Unsetenv("AFR_RUNNER_SECRET")
	port, err := strconv.Atoi(os.Getenv("AFR_RUNNER_PORT"))
	if runtime.GOOS != "linux" || err != nil || port < 1 || port > 65535 || !projectID.MatchString(project) || len(key) < 32 {
		return errors.New("invalid Linux runner configuration")
	}
	c := client{docker: docker{project}, url: fmt.Sprintf("http://127.0.0.1:%d", port), key: key,
		http: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	info, err := command(ctx, "info", "-f", "{{.OSType}} {{.CgroupVersion}} {{json .SecurityOptions}}")
	if err != nil || !strings.HasPrefix(info, "linux 2 ") || !strings.Contains(info, "seccomp") || c.clean(ctx) != nil {
		return errors.New("Docker Linux, cgroup v2 and seccomp required")
	}
	home, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	c.root = filepath.Join(home, "afr", project)
	if err = os.MkdirAll(c.root, 0700); err != nil {
		return err
	}
	if err = c.cleanupAttempts(); err != nil {
		return err
	}
	if err = c.prepare(ctx); err != nil {
		return err
	}
	log.Print("runner ready")
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if c.clean(ctx) != nil || c.cleanupAttempts() != nil {
					log.Print("runner: maintenance incomplete")
				}
			}
		}
	})
	// Preserve both existing graph and library slots even during large scans.
	for _, lane := range []string{"", "", "yara_search"} {
		wg.Go(func() {
			for ctx.Err() == nil {
				if err := c.once(ctx, lane); err != nil && ctx.Err() == nil {
					log.Print("runner: internal API unavailable or attempt expired")
					time.Sleep(time.Second)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(300 * time.Millisecond):
				}
			}
		})
	}
	wg.Wait()
	return nil
}

var attemptName = regexp.MustCompile("^attempt-[0-9]{1,10}$")

func (c *client) cleanupAttempts() error {
	dirs, err := os.ReadDir(c.root)
	if err != nil {
		return err
	}
	for _, entry := range dirs {
		if !entry.IsDir() || !attemptName.MatchString(entry.Name()) {
			continue
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		// Hard deadline for an assignment is nine minutes, including builds.
		if time.Since(st.ModTime()) > time.Hour {
			if err = os.RemoveAll(filepath.Join(c.root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
