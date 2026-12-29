//go:build e2e

package e2e

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	_ "time/tzdata"
)

const (
	instance = "e2e"
	redpanda = "clockwise-e2e-redpanda-1"
)

var (
	organizationURL = "http://localhost:8088/organization"
	attendanceURL   = "http://localhost:8102"
	worktimeURL     = "http://localhost:8105"
	streamURL       = "http://localhost:8088/worktime"
)

type service struct {
	name string
	env  string
	url  string
	bin  string
	args []string
	cmd  *exec.Cmd
	done chan error
}

type stack struct {
	root       string
	dir        string
	admin      string
	remoteSeed string
	services   map[string]*service
}

var st *stack

func TestMain(m *testing.M) {
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	if os.Getenv("E2E_REMOTE") != "" {
		return remote(m)
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		return 0, err
	}
	if err := os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", ""); err != nil {
		return 0, err
	}
	if err := os.Setenv("CLOCKWISE_INSTANCE", instance); err != nil {
		return 0, err
	}
	if err := otherStacksStopped(); err != nil {
		return 0, err
	}
	if err := portsFree("8101", "8102", "8105", "8107"); err != nil {
		return 0, err
	}
	dir, err := os.MkdirTemp("", "clockwise-e2e-")
	if err != nil {
		return 0, err
	}
	fmt.Println("e2e: binaries and logs in", dir)
	st = &stack{root: root, dir: dir, services: map[string]*service{}}
	defer st.stopAll()
	if err := st.prepare(); err != nil {
		return 0, err
	}
	return m.Run(), nil
}

func otherStacksStopped() error {
	out, err := exec.Command("docker", "ps", "--format", `{{.Label "com.docker.compose.project"}}`).Output()
	if err != nil {
		return fmt.Errorf("docker ps: %w", err)
	}
	for _, project := range strings.Fields(string(out)) {
		if strings.HasPrefix(project, "clockwise-") && project != "clockwise-"+instance {
			return fmt.Errorf("compose stack %s is running and holds the fixed ports: stop it first (CLOCKWISE_INSTANCE=%s deploy/compose.sh down)", project, strings.TrimPrefix(project, "clockwise-"))
		}
	}
	return nil
}

func portsFree(ports ...string) error {
	for _, p := range ports {
		l, err := net.Listen("tcp", "localhost:"+p)
		if err != nil {
			return fmt.Errorf("port %s is in use: stop the service listening on it: %w", p, err)
		}
		_ = l.Close()
	}
	return nil
}

func (s *stack) prepare() error {
	if _, err := s.output(s.root, nil, filepath.Join(s.root, "deploy/compose.sh"), "up", "postgres", "redpanda", "zitadel", "envoy"); err != nil {
		return err
	}
	org, att := filepath.Join(s.dir, "organization"), filepath.Join(s.dir, "attendance")
	work := filepath.Join(s.root, "services/worktime/target/release/worktime")
	if _, err := s.output(filepath.Join(s.root, "services/organization"), nil, "go", "build", "-o", org, "./cmd/organization"); err != nil {
		return err
	}
	if _, err := s.output(filepath.Join(s.root, "services/attendance"), nil, "go", "build", "-o", att, "./cmd/attendance"); err != nil {
		return err
	}
	if _, err := s.output(filepath.Join(s.root, "services/worktime"), []string{"SQLX_OFFLINE=true"}, "cargo", "build", "--release", "--bin", "worktime"); err != nil {
		return err
	}
	for name, bin := range map[string]string{"organization": org, "attendance": att, "worktime": work} {
		if _, err := s.withEnv(name, bin, "migrate"); err != nil {
			return err
		}
	}
	if _, err := s.withEnv("admin", org, "kafka-access"); err != nil {
		return err
	}
	if err := s.zitadelSetup(org); err != nil {
		return err
	}
	if err := s.badgeKey(org); err != nil {
		return err
	}
	token, err := s.withEnv("organization", org, "zitadel-setup", "--token")
	if err != nil {
		return err
	}
	s.admin = strings.TrimSpace(token)
	s.services["organization"] = &service{name: "organization", url: "http://localhost:8101", env: "organization-api", bin: org, args: []string{"serve"}}
	s.services["organization-access"] = &service{name: "organization-access", url: "http://localhost:8107", bin: org, args: []string{"serve-access"}}
	s.services["attendance"] = &service{name: "attendance", url: attendanceURL, bin: att, args: []string{"serve"}}
	s.services["worktime"] = &service{name: "worktime", url: worktimeURL, bin: work, args: []string{"api"}}
	for _, name := range []string{"organization", "organization-access", "attendance", "worktime"} {
		if err := s.start(name); err != nil {
			return err
		}
	}
	return nil
}

func (s *stack) output(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) //nolint:gosec
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s%s", name, strings.Join(args, " "), err, out, stderr.String())
	}
	return string(out), nil
}

func (s *stack) withEnv(service, bin string, args ...string) (string, error) {
	return s.output(s.root, nil, filepath.Join(s.root, "deploy/with-env.sh"), append([]string{service, bin}, args...)...)
}

func (s *stack) zitadelSetup(org string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	state := filepath.Join(home, ".local/state/clockwise", instance, "zitadel")
	var project string
	for range 60 {
		if project, err = s.withEnv("organization", org, "zitadel-setup", "--client-out", filepath.Join(state, "client-id")); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(state, "project-id"), []byte(project), 0o600)
}

func (s *stack) badgeKey(org string) error {
	out, err := s.withEnv("organization", "sh", "-c", `printf %s "${ORGANIZATION_BADGE_KEYS%%:*}"`)
	if err != nil {
		return err
	}
	_, err = s.withEnv("organization", org, "badge-keys", "activate", strings.TrimSpace(out))
	return err
}

func (s *stack) start(name string) error {
	svc := s.services[name]
	log, err := os.OpenFile(filepath.Join(s.dir, name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(s.root, "deploy/with-env.sh"), append([]string{cmp.Or(svc.env, name), svc.bin}, svc.args...)...) //nolint:gosec
	cmd.Dir = s.root
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return fmt.Errorf("start %s: %w", name, err)
	}
	svc.cmd, svc.done = cmd, make(chan error, 1)
	go func() {
		svc.done <- cmd.Wait()
		_ = log.Close()
	}()
	return s.ready(svc)
}

func (s *stack) ready(svc *service) error {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case err := <-svc.done:
			svc.done <- err
			return fmt.Errorf("%s exited before ready (%w), log %s", svc.name, err, filepath.Join(s.dir, svc.name+".log"))
		default:
		}
		if status, _, _, err := request(context.Background(), http.MethodGet, svc.url+"/readyz", "", nil, ""); err == nil && status == http.StatusOK {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%s not ready in 3 min, log %s", svc.name, filepath.Join(s.dir, svc.name+".log"))
}

func (s *stack) kill(name string, signal syscall.Signal) error {
	svc := s.services[name]
	if svc.cmd == nil {
		return nil
	}
	if err := syscall.Kill(-svc.cmd.Process.Pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %s: %w", name, err)
	}
	select {
	case err := <-svc.done:
		_ = err
	case <-time.After(30 * time.Second):
		return fmt.Errorf("%s did not stop in 30 s", name)
	}
	svc.cmd = nil
	return nil
}

func (s *stack) stopAll() {
	for name := range s.services {
		if err := s.kill(name, syscall.SIGTERM); err != nil {
			fmt.Fprintln(os.Stderr, "e2e:", err)
		}
	}
}

func docker(args ...string) error {
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil { //nolint:gosec
		return fmt.Errorf("docker %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func healthy(container string) error {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		out, err := exec.Command("docker", "inspect", "-f", "{{.State.Health.Status}}", container).Output() //nolint:gosec
		if err == nil && strings.TrimSpace(string(out)) == "healthy" {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("%s not healthy in 2 min", container)
}

func remote(m *testing.M) (int, error) {
	names := []string{"E2E_ORGANIZATION_URL", "E2E_ATTENDANCE_URL", "E2E_WORKTIME_URL", "E2E_ADMIN_TOKEN_CMD", "E2E_SEED_CMD"}
	values := map[string]string{}
	var missing []string
	for _, name := range names {
		if values[name] = os.Getenv(name); values[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return 0, fmt.Errorf("E2E_REMOTE needs %s", strings.Join(missing, ", "))
	}
	organizationURL, attendanceURL, worktimeURL = values["E2E_ORGANIZATION_URL"], values["E2E_ATTENDANCE_URL"], values["E2E_WORKTIME_URL"]
	streamURL = worktimeURL
	token, err := shell(values["E2E_ADMIN_TOKEN_CMD"])
	if err != nil {
		return 0, fmt.Errorf("admin token: %w", err)
	}
	st = &stack{admin: strings.TrimSpace(token), remoteSeed: values["E2E_SEED_CMD"], services: map[string]*service{}}
	return m.Run(), nil
}

func shell(command string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("sh", "-c", command) //nolint:gosec
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", command, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func requireLocalStack(t *testing.T) {
	t.Helper()
	if st.remoteSeed != "" {
		t.Skip("needs control of the local stack (broker stop, process kill); not run against a remote instance")
	}
}
