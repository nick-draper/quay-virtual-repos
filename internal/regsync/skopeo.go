package regsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Skopeo copies with `skopeo copy --all --preserve-digests`, so multi-arch
// images arrive whole and every digest stays identical on both registries.
// Identical digests are what lets a node pull the same image from either one.
type Skopeo struct {
	Path     string        // skopeo binary
	AuthFile string        // containers auth.json with both registries
	Timeout  time.Duration // per image
	Retries  int
	// TLSVerify false passes --src-tls-verify=false/--dest-tls-verify=false.
	// Only for tests against plain-HTTP registries.
	TLSVerify bool
}

func (s *Skopeo) Copy(ctx context.Context, srcRef, dstRef string) error {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := []string{"copy", "--all", "--preserve-digests", "--retry-times", fmt.Sprint(s.Retries)}
	if s.AuthFile != "" {
		args = append(args, "--authfile", s.AuthFile)
	}
	if !s.TLSVerify {
		args = append(args, "--src-tls-verify=false", "--dest-tls-verify=false")
	}
	args = append(args, "docker://"+srcRef, "docker://"+dstRef)
	cmd := exec.CommandContext(ctx, s.Path, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("skopeo copy timed out after %s", timeout)
		}
		return fmt.Errorf("skopeo copy: %v: %s", err, msg)
	}
	return nil
}

// WriteAuthFile writes a containers auth.json for both registries, readable
// only by this user, and returns its path.
func WriteAuthFile(dir string, regs ...*Registry) (string, error) {
	auths := map[string]map[string]string{}
	for _, r := range regs {
		if r.User == "" {
			continue
		}
		auths[r.Host()] = map[string]string{
			"auth": base64.StdEncoding.EncodeToString([]byte(r.User + ":" + r.Pass)),
		}
	}
	data, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "sync-auth-*.json")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	return f.Name(), nil
}
