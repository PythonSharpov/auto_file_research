package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/PythonSharpov/auto_file_research/backend/internal/executor"
)

var yaraWheels = map[string]executor.Wheel{
	"amd64": {SHA256: "9d9a58b7dc87411a2443d2e0382a111bd892aef9f6db2a1ebb4a9215eef0db71", File: "99/ee/21477d4c83e7f267ff7d61a518eb1b2d3eb7877031c5c07bd1dc0a54eb95/yara_python-4.5.4-cp313-cp313-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", Module: "yara"},
	"arm64": {SHA256: "93f5f5aba88e2ed2aaebfbb697433a0c8020c6a6c6a711e900a29e9b512d5c3a", File: "87/9b/e21f534f33062f2e5f6dceec3cb4918f4923264b1609652adc0c83fe2bde/yara_python-4.5.4-cp313-cp313-manylinux_2_17_aarch64.manylinux2014_aarch64.whl", Module: "yara"},
}

func (c *client) fetchWheel(ctx context.Context, dir string, w executor.Wheel) error {
	cache := filepath.Join(c.root, "wheels")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	cached := filepath.Join(cache, w.SHA256)
	if f, err := os.Open(cached); err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, 16<<20))
		f.Close()
		if readErr == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == w.SHA256 {
			return writeInput(dir, filepath.Base(w.File), data)
		}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://files.pythonhosted.org/packages/"+w.File, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if res.StatusCode != 200 || err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != w.SHA256 {
		return errors.New("wheel integrity")
	}
	if err = writeInput(dir, filepath.Base(w.File), b); err != nil {
		return err
	}
	// Publishing a verified wheel is best effort. Concurrent downloads are safe.
	tmp, err := os.CreateTemp(cache, ".wheel-")
	if err == nil {
		defer os.Remove(tmp.Name())
		_, writeErr := tmp.Write(b)
		if tmp.Close() == nil && writeErr == nil {
			_ = os.Rename(tmp.Name(), cached)
		}
	}
	return nil
}

type manifest struct {
	Image  string                    `json:"image"`
	Base   string                    `json:"base"`
	Python string                    `json:"python"`
	Wheels map[string]executor.Wheel `json:"wheels"`
}

func (c *client) buildImage(ctx context.Context, dir string, in executor.Input) executor.Output {
	lock := map[string]executor.Wheel{}
	if in.Kind != "runtime" && in.Kind != "environment" {
		return executor.Output{Error: "invalid_kind"}
	}
	pins, err := executor.Requirements(strings.Join(in.Packages, "\n"))
	if err != nil || in.Metadata != nil || in.Source != "" || in.Image != executor.Images[in.Python] || in.Image == "" {
		return executor.Output{Error: "invalid_spec"}
	}
	for _, pin := range pins {
		lock[pin] = executor.Wheels[pin]
	}
	m, err := c.makeImage(ctx, dir, in.Python, lock)
	if err != nil {
		return executor.Output{Error: err.Error()}
	}
	b, _ := json.Marshal(m)
	return executor.Output{Payload: b}
}

// The probe only imports catalog packages in a fresh read-only container.
// Never repeat an installation, user module, or failed isolation check here.
func imageProbe(ctx context.Context, run func() executor.Output) executor.Output {
	for attempt := 1; ; attempt++ {
		out := run()
		switch out.Error {
		case "":
			return out
		case "timeout", "runner_unavailable":
			log.Printf("image probe attempt=%d reason=%s", attempt, out.Error)
			if attempt == 1 && ctx.Err() == nil {
				continue
			}
		case "isolation_unavailable", "invalid_result", "memory_limit":
			log.Printf("image probe attempt=%d reason=%s", attempt, out.Error)
		default:
			log.Printf("image probe attempt=%d reason=other", attempt)
		}
		return out
	}
}

func (c *client) makeImage(ctx context.Context, dir, version string, lock map[string]executor.Wheel) (manifest, error) {
	base := executor.Images[version]
	m := manifest{Base: base, Wheels: lock}
	id, err := command(ctx, "image", "inspect", "-f", "{{.Id}}", base)
	if err != nil {
		if _, err = command(ctx, "pull", "--quiet", base); err != nil {
			return m, errors.New("pull_failed")
		}
		id, err = command(ctx, "image", "inspect", "-f", "{{.Id}}", base)
	}
	if err != nil || !imageID.MatchString(id) {
		return m, errors.New("invalid_image")
	}
	m.Image = id
	var modules []string
	var req strings.Builder
	for _, pin := range slices.Sorted(maps.Keys(lock)) {
		w := lock[pin]
		if c.fetchWheel(ctx, dir, w) != nil {
			return m, errors.New("wheel_unavailable")
		}
		modules = append(modules, w.Module)
		fmt.Fprintf(&req, "%s --hash=sha256:%s\n", pin, w.SHA256)
	}
	if len(lock) > 0 {
		site := filepath.Join(dir, "site")
		if os.Mkdir(site, 0700) != nil || os.Chmod(site, 0777) != nil || writeInput(dir, "requirements.txt", []byte(req.String())) != nil {
			return m, errors.New("staging_failed")
		}
		result := c.run(ctx, dir, id, "install.py", build, executor.Input{})
		if result.Error != "" {
			return m, errors.New("install_failed")
		}
		// Dockerfile contains no RUN, and its sole input comes from our wheel catalog.
		if os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+base+"\nCOPY --chmod=755 site/ /opt/afr/\n"), 0600) != nil {
			return m, errors.New("staging_failed")
		}
		tag := c.project + "-env-" + fmt.Sprintf("%x", sha256.Sum256([]byte(version+req.String())))[:20] + ":local"
		if _, err = command(ctx, "build", "--network=none", "-q", "--label", "afr.owner="+c.project, "-t", tag, dir); err != nil {
			return m, errors.New("build_failed")
		}
		m.Image, err = command(ctx, "image", "inspect", "-f", "{{.Id}}", tag)
		if err != nil || !imageID.MatchString(m.Image) {
			return m, errors.New("invalid_image")
		}
	}
	if modules == nil {
		modules = []string{}
	}
	data, _ := json.Marshal(modules)
	if writeInput(dir, "modules.json", data) != nil {
		return m, errors.New("staging_failed")
	}
	probe := imageProbe(ctx, func() executor.Output {
		return c.run(ctx, dir, m.Image, "probe.py", normal, executor.Input{})
	})
	if probe.Error != "" {
		return m, errors.New("probe_failed")
	}
	if json.Unmarshal(probe.Payload, &m.Python) != nil || !strings.HasPrefix(m.Python, version+".") {
		log.Print("image probe reason=version_mismatch")
		return m, errors.New("probe_failed")
	}
	return m, nil
}
func (c *client) prepare(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 8*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp(c.root, "attempt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = setupDir(dir); err != nil {
		return err
	}
	wheel, ok := yaraWheels[runtime.GOARCH]
	if !ok {
		return errors.New("unsupported architecture")
	}
	m, err := c.makeImage(ctx, dir, "3.13", map[string]executor.Wheel{executor.YaraEngine: wheel})
	if err != nil {
		return err
	}
	c.yara = m.Image
	c.base, err = command(ctx, "image", "inspect", "-f", "{{.Id}}", m.Base)
	if err != nil || !imageID.MatchString(c.base) {
		return errors.New("base image unavailable")
	}
	return c.verifyGuard(ctx, dir, c.base)
}
