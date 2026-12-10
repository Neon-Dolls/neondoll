package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	body "github.com/Neon-Dolls/neondoll/Core/Body"
	capabilities "github.com/Neon-Dolls/neondoll/DollLink/Capabilities"
	execution "github.com/Neon-Dolls/neondoll/DollLink/Execution"
)

type shellAdvertisement struct{ sessionID, bodyID string }

// Observe accepted advertisements, not raw messages or stale Registry entries.
// All authentication and registration decisions remain with production Core.
type shellRegistrationObserver struct {
	*body.RemoteRegistrar
	advertisements chan<- shellAdvertisement
}

func (o shellRegistrationObserver) CapabilitiesAdvertised(ctx context.Context, sessionID, bodyID string, advertised []capabilities.Capability) error {
	if err := o.RemoteRegistrar.CapabilitiesAdvertised(ctx, sessionID, bodyID, advertised); err != nil {
		return err
	}
	select {
	case o.advertisements <- shellAdvertisement{sessionID, bodyID}:
	default:
		// The observer must never block or change registration behavior.
	}
	return nil
}

func (d *ShellBodyDriver) runInterruptedExecution(ctx context.Context) error {
	ads := make(chan shellAdvertisement, 8)
	s, err := d.connectWithMode(ctx, "--serve-core5", ads)
	if err != nil {
		return fmt.Errorf("initial --serve-core5 readiness: %w", err)
	}
	defer s.Close()

	initial, err := waitShellAdvertisement(ctx, d.config.Timeout, ads, "")
	if err != nil {
		return fmt.Errorf("initial advertisement: %w", err)
	}
	if initial.bodyID != s.bodyID || initial.sessionID == "" {
		return fmt.Errorf("initial advertisement %+v, want enrolled Body %s on an authenticated session", initial, s.bodyID)
	}

	const interruptedID = "shellbody-interrupted"
	marker := filepath.Join(s.directory, interruptedID+".starts")
	request := body.ExecutionRequest{ExecutionID: interruptedID, Doll: "acceptance-doll", Body: body.BodyID(s.bodyID), Capability: "process", Operation: "run",
		Arguments: map[string]any{
			"command": "/bin/sh",
			// Fixed fixture, not user/model input. Append once on every invocation,
			// then exec in place so the marker PID is the Body's direct child.
			"args":      []string{"-c", `printf '%s\n' "$$" >> "$1" || exit 1; exec sleep 60`, "fixture", marker},
			"timeout_s": 45,
		},
	}
	requestCtx, cancelRequest := context.WithTimeout(ctx, d.config.Timeout+5*time.Second)
	defer cancelRequest()
	done := make(chan body.ExecutionResult, 1)
	guard := s.core.guard
	go func() { done <- guard.ExecuteContext(requestCtx, request) }()

	var pid int
	err = pollShellCheckpoint(ctx, d.config.Timeout, func() (bool, error) {
		select {
		case result := <-done:
			return false, fmt.Errorf("request returned before WebSocket drop: %+v", result)
		default:
		}
		data, err := os.ReadFile(marker)
		if errors.Is(err, os.ErrNotExist) || (err == nil && len(data) == 0) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		pid, err = strconv.Atoi(strings.TrimSuffix(string(data), "\n"))
		if err != nil || pid <= 1 || !strings.HasSuffix(string(data), "\n") {
			return false, fmt.Errorf("expected one child PID in execution marker, got %q", data)
		}
		return true, syscall.Kill(pid, 0)
	})
	if err != nil {
		return fmt.Errorf("wait for interrupted child to start: %w; Shell Body: %s", err, s.process.Diagnostics())
	}
	// Invalidate only the transport. Do not stop the Body, Core, or request
	// context; the socket drop must release the Guard call and reap the child.
	s.core.server.DisconnectBody(initial.bodyID)
	select {
	case result := <-done:
		if result.ExecutionID != interruptedID || result.Status != body.StatusFailed || !strings.Contains(result.Error, execution.ErrDisconnected.Error()) {
			return fmt.Errorf("interrupted request must end with a correlated disconnect failure: %+v", result)
		}
	case <-requestCtx.Done():
		return fmt.Errorf("wait for interrupted Guard call: %w", requestCtx.Err())
	}
	if err := pollShellCheckpoint(ctx, 5*time.Second, func() (bool, error) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return true, nil // A zombie would still answer kill(pid, 0).
		}
		return false, err
	}); err != nil {
		return fmt.Errorf("interrupted direct child PID %d was not reaped after socket drop: %w; Shell Body: %s", pid, err, s.process.Diagnostics())
	}

	reconnected, err := waitShellAdvertisement(ctx, d.config.Timeout, ads, initial.sessionID)
	if err != nil {
		return fmt.Errorf("wait for new authenticated session for Body %s: %w; Shell Body: %s", s.bodyID, err, s.process.Diagnostics())
	}
	if reconnected.bodyID != initial.bodyID || reconnected.sessionID == "" || s.process.Exited() {
		return fmt.Errorf("expected original Shell Body process to re-advertise under %s, got %+v (process exited=%t)", initial.bodyID, reconnected, s.process.Exited())
	}

	const freshID = "shellbody-after-interruption"
	freshCtx, cancelFresh := context.WithTimeout(ctx, d.config.Timeout)
	defer cancelFresh()
	fresh := s.core.guard.ExecuteContext(freshCtx, body.ExecutionRequest{ExecutionID: freshID, Doll: "acceptance-doll", Body: body.BodyID(initial.bodyID), Capability: "process", Operation: "run",
		Arguments: map[string]any{"command": "printf", "args": []string{"%s", freshID}},
	})
	var output struct {
		Stdout string `json:"stdout"`
	}
	if fresh.ExecutionID != freshID || fresh.Status != body.StatusSuccess || json.Unmarshal([]byte(fresh.Output), &output) != nil || output.Stdout != freshID {
		return fmt.Errorf("fresh execution on reauthenticated Shell Body did not return the expected correlated result: %+v", fresh)
	}

	// Keep the marker through recovery and a bounded post-result observation
	// window: a replay may dispatch a worker without ever returning a result.
	want := strconv.Itoa(pid) + "\n"
	observeUntil := time.Now().Add(500 * time.Millisecond)
	if err := pollShellCheckpoint(ctx, time.Second, func() (bool, error) {
		data, err := os.ReadFile(marker)
		if err != nil {
			return false, err
		}
		if string(data) != want {
			return false, fmt.Errorf("execution marker = %q, want exactly one start %q", data, want)
		}
		if s.process.Exited() {
			return false, fmt.Errorf("original Shell Body process exited: %s", s.process.Diagnostics())
		}
		return !time.Now().Before(observeUntil), nil
	}); err != nil {
		return fmt.Errorf("no replay after reconnect: %w", err)
	}
	return nil
}

func waitShellAdvertisement(ctx context.Context, timeout time.Duration, ads <-chan shellAdvertisement, previous string) (shellAdvertisement, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		select {
		case ad := <-ads:
			if ad.sessionID != previous {
				return ad, nil
			}
		case <-ctx.Done():
			return shellAdvertisement{}, ctx.Err()
		}
	}
}

func pollShellCheckpoint(ctx context.Context, timeout time.Duration, check func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if ready, err := check(); ready || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return ctx.Err()
}
