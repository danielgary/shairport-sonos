package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/danielgary/shairport-sonos/internal/bridge"
	"github.com/danielgary/shairport-sonos/internal/config"
	"github.com/danielgary/shairport-sonos/internal/supervisor"
	"gopkg.in/yaml.v3"
)

type ProcessBackend struct{}
type discoveryGroup struct{ *supervisor.Group }

func (d discoveryGroup) Errors() <-chan error { return d.Group.Errors }
func (ProcessBackend) Discovery(ctx context.Context, c config.Config) (DiscoveryProcess, error) {
	id, err := supervisor.LoadIdentity(c)
	if err != nil {
		return nil, err
	}
	g := supervisor.New()
	if err = g.StartDiscovery(ctx, c, id); err != nil {
		g.Stop()
		return nil, err
	}
	return discoveryGroup{g}, nil
}

type endpointProcess struct {
	mu     sync.Mutex
	status EndpointStatus
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *endpointProcess) Snapshot() EndpointStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}
func (p *endpointProcess) set(state string, ready bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status.State = state
	p.status.Ready = ready
	if !ready {
		p.status.TargetAvailable = false
	}
	p.status.LastError = ""
	if err != nil {
		p.status.LastError = err.Error()
	}
}
func (p *endpointProcess) Stop() { p.cancel(); <-p.done }
func (ProcessBackend) Endpoint(parent context.Context, c config.Config) (EndpointProcess, error) {
	data, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(filepath.Dir(c.Runtime.Socket), "endpoint.yaml")
	if err = writeAtomic(file, data); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	p := &endpointProcess{cancel: cancel, done: make(chan struct{}), status: EndpointStatus{State: "starting"}}
	go p.run(ctx, exe, file, c.Network.Management)
	return p, nil
}
func (p *endpointProcess) run(ctx context.Context, exe, file, address string) {
	defer close(p.done)
	transport := &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 1, IdleConnTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return
		}
		if attempt > 0 {
			p.set("recovering", false, lastErr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		cmd := exec.Command(exe, "run", "--config", file)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		cmd.WaitDelay = 2 * time.Second
		configureProcess(cmd)
		if err := cmd.Start(); err != nil {
			lastErr = err
			continue
		}
		p.set("starting", false, nil)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		poll := time.NewTicker(time.Second)
		lastHealthy := time.Now()
		exited := false
		for !exited {
			select {
			case <-ctx.Done():
				poll.Stop()
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					cmd.Process.Kill()
				}
				select {
				case <-done:
				case <-time.After(40 * time.Second):
					killProcessGroup(cmd)
					cmd.Process.Kill()
					<-done
				}
				killProcessGroup(cmd)
				return
			case err := <-done:
				poll.Stop()
				killProcessGroup(cmd)
				lastErr = err
				if lastErr == nil {
					lastErr = errors.New("endpoint process exited unexpectedly")
				}
				exited = true
			case <-poll.C:
				if time.Since(lastHealthy) > 20*time.Second {
					poll.Stop()
					_ = cmd.Process.Signal(syscall.SIGTERM)
					select {
					case <-done:
					case <-time.After(40 * time.Second):
						killProcessGroup(cmd)
						_ = cmd.Process.Kill()
						<-done
					}
					killProcessGroup(cmd)
					lastErr = errors.New("endpoint readiness unavailable for 20 seconds")
					exited = true
					continue
				}
				req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+address+"/status", nil)
				res, err := client.Do(req)
				if err != nil {
					p.set("starting", false, errors.New("endpoint status unavailable"))
					continue
				}
				var v bridge.Status
				err = json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&v)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 {
					p.set("starting", false, errors.New("invalid endpoint status"))
					continue
				}
				p.set(v.State, v.Ready, nil)
				if v.Ready {
					lastHealthy = time.Now()
				}
				p.mu.Lock()
				p.status.LastError = v.LastError
				p.status.TargetAvailable = v.TargetAvailable
				p.mu.Unlock()
			}
		}
	}
	p.set("failed", false, fmt.Errorf("endpoint restart budget exhausted: %w", lastErr))
}
