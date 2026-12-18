//go:build e2e

// Package e2e is the end-to-end test of the booking path (ADR-0014 D8, ADR-0015): it builds and
// starts every service on the host against the Docker stack from `make up`, then drives the apps'
// and the ops console's flows through the BFFs and the device gateway. Run it with `make e2e`.
//
// E2E_EXTERNAL=1 uses services that are already running (make run-*) instead of starting them;
// the log checks then need E2E_LOGS, a folder holding <service>.log for each service.
package e2e

import (
	"bufio"
	"context"
	"errors"
	"flag"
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

	"github.com/h2a26/go/internal/devca"
)

// service is one deployable: its binary, the env prefix of its addresses, and whether it has a
// schema to migrate.
type service struct {
	name, prefix string
	migrate      bool
}

// services in start order; the BFFs last, as they call the others.
var services = []service{
	{"identity", "IDENTITY", true},
	{"driver-supply", "SUPPLY", true},
	{"trip", "TRIP", true},
	{"location", "LOCATION", false},
	{"maps", "MAPS", true},
	{"pricing", "PRICING", true},
	{"dispatch", "DISPATCH", true},
	{"device-gateway", "GATEWAY", false},
	{"push-router", "PUSH", false},
	{"ledger", "LEDGER", true},
	{"payments", "PAYMENTS", true},
	{"trust-safety", "TRUST_SAFETY", true},
	{"rider-bff", "RIDER_BFF", false},
	{"driver-bff", "DRIVER_BFF", false},
	{"ops-bff", "OPS_BFF", false},
}

const devIdP = "http://localhost:8400"

type stack struct {
	root, bin, logs string
	env             map[string]string
	procs           []*proc
	external        bool
}

// proc is a running service; done closes when it exits, with err set.
type proc struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

var st *stack

func TestMain(m *testing.M) {
	flag.Parse()
	s := &stack{external: os.Getenv("E2E_EXTERNAL") == "1", logs: os.Getenv("E2E_LOGS")}
	if err := s.start(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		s.stop()
		os.Exit(1)
	}
	st = s
	code := m.Run()
	s.stop()
	if s.logs != "" {
		fmt.Println("e2e: service logs in", s.logs)
	}
	os.Exit(code)
}

func (s *stack) start() error {
	root, err := filepath.Abs("..")
	if err != nil {
		return err
	}
	s.root = root
	if s.env, err = readEnv(filepath.Join(root, "deploy/local/.env.example")); err != nil {
		return err
	}
	// The same configuration as `make run-*`, with info logs and a shorter search so a lost offer
	// fails the test sooner.
	s.env["LOG_LEVEL"], s.env["LOG_FORMAT"], s.env["DISPATCH_SEARCH_TIMEOUT"] = "info", "json", "60s"
	// A failed capture turns into an unpaid balance in seconds.
	s.env["PAYMENTS_CAPTURE_SCHEDULE"] = "0s,1s,2s"
	s.env["TRUST_SAFETY_EVIDENCE_EVERY"] = "1s"
	s.env["PAYMENTS_DISPUTE_EVERY"] = "2s"
	if s.external {
		return s.waitReady(30 * time.Second)
	}
	// Routes and the final fare's map matching need Valhalla with Malaysia's tiles.
	if res, err := http.Get(s.env["MAPS_VALHALLA_URL"] + "/status"); err != nil || res.StatusCode != http.StatusOK {
		return fmt.Errorf("valhalla is not answering at %s: run `make maps-tiles` once, then `make up`", s.env["MAPS_VALHALLA_URL"])
	} else {
		_ = res.Body.Close()
	}
	if busy := s.busyPorts(); len(busy) > 0 {
		return fmt.Errorf("ports already in use: %s; stop the services running there (make run-*) or set E2E_EXTERNAL=1 to test them",
			strings.Join(busy, ", "))
	}
	// Every service serves and calls over mTLS with its own identity (ADR-0017).
	if err := devca.Ensure(filepath.Join(root, s.env["MESH_CERT_DIR"]), false, devca.Names...); err != nil {
		return err
	}
	if s.bin, err = os.MkdirTemp("", "rh-e2e-bin-"); err != nil {
		return err
	}
	if s.logs == "" {
		if s.logs, err = os.MkdirTemp("", "rh-e2e-logs-"); err != nil {
			return err
		}
	}
	fmt.Println("e2e: building the services")
	build := exec.Command("go", "build", "-o", s.bin+"/", "./services/...", "./tools/devidp")
	build.Dir, build.Stdout, build.Stderr = root, os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	for _, sv := range services {
		if !sv.migrate {
			continue
		}
		c := s.cmd(sv.name, "migrate")
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("%s migrate: %w\n%s", sv.name, err, out)
		}
	}
	fmt.Println("e2e: starting the services; logs in", s.logs)
	if err := s.spawn("devidp"); err != nil {
		return err
	}
	for _, sv := range services {
		if err := s.spawn(sv.name, "serve"); err != nil {
			return err
		}
	}
	return s.waitReady(90 * time.Second)
}

func (s *stack) cmd(name string, args ...string) *exec.Cmd {
	c := exec.Command(filepath.Join(s.bin, name), args...)
	c.Dir = s.root
	c.Env = os.Environ()
	for k, v := range s.env {
		c.Env = append(c.Env, k+"="+v)
	}
	return c
}

func (s *stack) spawn(name string, args ...string) error {
	f, err := os.Create(filepath.Join(s.logs, name+".log"))
	if err != nil {
		return err
	}
	c := s.cmd(name, args...)
	c.Stdout, c.Stderr = f, f
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	p := &proc{name: name, cmd: c, done: make(chan struct{})}
	go func() { p.err = c.Wait(); _ = f.Close(); close(p.done) }()
	s.procs = append(s.procs, p)
	return nil
}

// stop sends SIGTERM to every service, BFFs first, and kills those still running after 20 s.
func (s *stack) stop() {
	for i := len(s.procs) - 1; i >= 0; i-- {
		_ = s.procs[i].cmd.Process.Signal(syscall.SIGTERM)
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, p := range s.procs {
		select {
		case <-p.done:
		case <-time.After(time.Until(deadline)):
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			<-p.done
		}
	}
	s.procs = nil
	if s.bin != "" {
		_ = os.RemoveAll(s.bin)
	}
}

// waitReady polls each service's /readyz and the IdP's discovery document.
func (s *stack) waitReady(limit time.Duration) error {
	urls := map[string]string{"devidp": devIdP + "/.well-known/openid-configuration"}
	for _, sv := range services {
		urls[sv.name] = "http://localhost" + s.env[sv.prefix+"_ADMIN_ADDR"] + "/readyz"
	}
	deadline := time.Now().Add(limit)
	for name, u := range urls {
		for {
			res, err := http.Get(u)
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					break
				}
			}
			if exited := s.exited(name); exited != "" {
				return fmt.Errorf("%s exited: %s\n%s", name, exited, s.tail(name, 20))
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s not ready at %s after %s\n%s", name, u, limit, s.tail(name, 20))
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	return nil
}

func (s *stack) exited(name string) string {
	for _, p := range s.procs {
		if p.name != name {
			continue
		}
		select {
		case <-p.done:
			return fmt.Sprint(p.err)
		default:
		}
	}
	return ""
}

func (s *stack) tail(name string, n int) string {
	if s.logs == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.logs, name+".log"))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// busyPorts lists the TCP ports of the configuration that something already answers on.
func (s *stack) busyPorts() []string {
	ports := []string{":8400", ":" + strings.TrimPrefix(s.env["PAYMENTS_DEVPSP_ADDR"], "localhost:")}
	for k, v := range s.env {
		if strings.HasSuffix(k, "_ADDR") && strings.HasPrefix(v, ":") {
			ports = append(ports, v)
		}
	}
	var busy []string
	for _, p := range ports {
		if c, err := net.DialTimeout("tcp", "localhost"+p, 200*time.Millisecond); err == nil {
			_ = c.Close()
			busy = append(busy, p)
		}
	}
	return busy
}

// readEnv reads KEY=VALUE lines, skipping comments and blanks.
func readEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s: bad line %q", path, line)
		}
		env[k] = v
	}
	return env, sc.Err()
}

// eventually retries f every 250 ms until it returns nil or the time is up.
func eventually(ctx context.Context, limit time.Duration, f func() error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		err := f()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}
