package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// On macOS Chrome helpers can release inherited output descriptors over a
// second after the browser has exited. This budget is only for pipe draining.
// The page deadline, virtual-time budget and process-tree checks still apply.
const frontendBrowserDrainDelay = 2 * time.Second

var errFrontendBrowserCleanup = errors.New("browser fixture cleanup failed")

func frontendBrowserProcessResult(commandErr, cleanupErr error) error {
	if cleanupErr != nil {
		return errors.Join(commandErr, errFrontendBrowserCleanup, cleanupErr)
	}
	return commandErr
}

func runFrontendBrowserCommand(cmd *exec.Cmd) error {
	tree, err := prepareFrontendBrowserProcessTree(cmd)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return frontendBrowserProcessResult(err, tree.terminate(nil))
	}
	if err := tree.attach(cmd.Process); err != nil {
		_ = tree.terminate(cmd.Process)
		return frontendBrowserProcessResult(errors.Join(err, cmd.Wait()), tree.finalError(cmd.Process))
	}
	waitErr := cmd.Wait()
	_ = tree.terminate(cmd.Process)
	return frontendBrowserProcessResult(waitErr, tree.finalError(cmd.Process))
}

type frontendBrowserOutputPipe struct {
	reader *os.File
	writer *os.File
	done   chan error
}

type frontendBrowserOwnedOutput struct {
	pipes [2]frontendBrowserOutputPipe
}

type frontendBrowserLockedOutput struct {
	mu     *sync.Mutex
	writer io.Writer
}

func (output frontendBrowserLockedOutput) Write(value []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.writer.Write(value)
}

// Paced fixtures use bounded, nonblocking in-memory writers. Own their pipes so
// Cmd.Wait observes parent exit before waiting for descriptors inherited by
// renderers. Do not use Cmd.StdoutPipe: Wait would close its read end too early.
func newFrontendBrowserOwnedOutput(stdout, stderr io.Writer) (*frontendBrowserOwnedOutput, error) {
	output := &frontendBrowserOwnedOutput{}
	for index := range output.pipes {
		reader, writer, err := os.Pipe()
		if err != nil {
			for _, pipe := range output.pipes[:index] {
				_ = pipe.reader.Close()
				_ = pipe.writer.Close()
			}
			return nil, err
		}
		output.pipes[index] = frontendBrowserOutputPipe{reader: reader, writer: writer, done: make(chan error, 1)}
	}
	// The same writer is legal for both streams, including bytes.Buffer and the
	// bounded diagnostic writer. Serialize writes without adding a third copy.
	var writeMu sync.Mutex
	for index, destination := range []io.Writer{stdout, stderr} {
		if destination == nil {
			destination = io.Discard
		}
		pipe := output.pipes[index]
		go func() {
			_, err := io.Copy(frontendBrowserLockedOutput{mu: &writeMu, writer: destination}, pipe.reader)
			closeErr := pipe.reader.Close()
			if errors.Is(closeErr, os.ErrClosed) {
				closeErr = nil
			}
			pipe.done <- errors.Join(err, closeErr)
		}()
	}
	return output, nil
}

func (output *frontendBrowserOwnedOutput) closeWriters() error {
	return errors.Join(output.pipes[0].writer.Close(), output.pipes[1].writer.Close())
}

func (output *frontendBrowserOwnedOutput) drain() error {
	// One deadline covers both streams. A retained writer must remain an error,
	// even when forcibly closing our read ends releases the copy goroutines.
	timer := time.NewTimer(frontendBrowserDrainDelay)
	defer timer.Stop()
	var failures []error
	for index, pipe := range output.pipes {
		select {
		case err := <-pipe.done:
			failures = append(failures, err)
		case <-timer.C:
			failures = append(failures, exec.ErrWaitDelay)
			for _, pending := range output.pipes[index:] {
				_ = pending.reader.Close()
			}
			for _, pending := range output.pipes[index:] {
				failures = append(failures, <-pending.done)
			}
			return errors.Join(failures...)
		}
	}
	return errors.Join(failures...)
}

// Only the paced/CDP path uses this ordering. Its caller separately proves the
// owned-target retirement and Browser.close dispatch; a zero exit alone is not
// a successful browser scenario. The generic dump-DOM runner stays unchanged.
func runFrontendBrowserPacedCommand(cmd *exec.Cmd) error {
	tree, err := prepareFrontendBrowserProcessTree(cmd)
	if err != nil {
		return err
	}
	output, err := newFrontendBrowserOwnedOutput(cmd.Stdout, cmd.Stderr)
	if err != nil {
		return frontendBrowserProcessResult(err, tree.terminate(nil))
	}
	cmd.Stdout, cmd.Stderr = output.pipes[0].writer, output.pipes[1].writer
	startErr := cmd.Start()
	writeErr := output.closeWriters()
	if startErr != nil {
		return frontendBrowserProcessResult(errors.Join(startErr, writeErr, output.drain()), tree.terminate(nil))
	}
	attachErr := tree.attach(cmd.Process)
	if attachErr != nil {
		_ = tree.terminate(cmd.Process)
	}
	waitErr := cmd.Wait()
	_ = tree.terminate(cmd.Process)
	cleanupErr := tree.finalError(cmd.Process)
	return frontendBrowserProcessResult(errors.Join(attachErr, waitErr, writeErr, output.drain()), cleanupErr)
}

// Every descendant acknowledges a private local connection and inherits the
// parent's stdout/stderr. TCP probes establish that the actual process stopped,
// without interpreting a PID that the OS may have reused as a live fixture.
func TestFrontendBrowserProcessFixture(t *testing.T) {
	address := os.Getenv("TOSUB2_BROWSER_TREE_ADDRESS")
	if address == "" {
		return
	}
	role := os.Getenv("TOSUB2_BROWSER_TREE_ROLE")
	childRole := map[string]string{"parent": "child", "child": "grandchild"}[role]
	if childRole != "" {
		executable, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := exec.Command(executable, "-test.run=^TestFrontendBrowserProcessFixture$")
		child.Env = frontendBrowserFixtureEnv(address, childRole)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if child.Start() != nil {
			os.Exit(3)
		}
	}
	connection, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		os.Exit(4)
	}
	defer connection.Close()
	if json.NewEncoder(connection).Encode(struct {
		Role string
		PID  int
	}{role, os.Getpid()}) != nil {
		os.Exit(5)
	}
	message := make([]byte, 1)
	for {
		if _, err = io.ReadFull(connection, message); err != nil {
			os.Exit(0)
		}
		if message[0] == 'X' || message[0] == 'E' {
			_, _ = fmt.Fprintln(os.Stdout, "fixture-"+role+"-stdout-end")
			_, _ = fmt.Fprintln(os.Stderr, "fixture-"+role+"-stderr-end")
			if message[0] == 'E' {
				os.Exit(7)
			}
			os.Exit(0)
		}
		if _, err = connection.Write(message); err != nil {
			os.Exit(0)
		}
	}
}

func frontendBrowserFixtureEnv(address, role string) []string {
	var environment []string
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "TOSUB2_BROWSER_TREE_ADDRESS=") && !strings.HasPrefix(item, "TOSUB2_BROWSER_TREE_ROLE=") {
			environment = append(environment, item)
		}
	}
	return append(environment, "TOSUB2_BROWSER_TREE_ADDRESS="+address, "TOSUB2_BROWSER_TREE_ROLE="+role)
}

func TestFrontendBrowserProcessTreeCleanup(t *testing.T) {
	for _, mode := range []string{"cancel", "deadline", "parent-exit"} {
		t.Run(mode, func(t *testing.T) { verifyFrontendBrowserProcessCleanup(t, mode) })
	}
}

func verifyFrontendBrowserProcessCleanup(t *testing.T, mode string) {
	verifyFrontendBrowserProcessCleanupWithRunner(t, mode, false)
}

func TestFrontendBrowserPacedProcessTreeCleanup(t *testing.T) {
	for _, mode := range []string{"cancel", "deadline", "parent-exit", "nonzero-exit", "shared-output"} {
		t.Run(mode, func(t *testing.T) { verifyFrontendBrowserProcessCleanupWithRunner(t, mode, true) })
	}
}

func verifyFrontendBrowserProcessCleanupWithRunner(t *testing.T, mode string, paced bool) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if mode == "deadline" {
		cancel()
		ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestFrontendBrowserProcessFixture$")
	cmd.Env = frontendBrowserFixtureEnv(listener.Addr().String(), "parent")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	runner := runFrontendBrowserCommand
	var stdout, stderr bytes.Buffer
	if paced {
		runner = runFrontendBrowserPacedCommand
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if mode == "shared-output" {
			cmd.Stderr = &stdout
		}
	}
	done := make(chan error, 1)
	go func() { done <- runner(cmd) }()
	other := exec.Command(executable, "-test.run=^TestFrontendBrowserProcessFixture$")
	other.Env = frontendBrowserFixtureEnv(listener.Addr().String(), "unrelated")
	if err := other.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	connections := map[string]net.Conn{}
	var waitResult error
	var waited bool
	t.Cleanup(func() {
		cancel()
		for _, connection := range connections {
			_ = connection.SetDeadline(time.Now().Add(time.Second))
			_, _ = connection.Write([]byte{'X'})
			_ = connection.Close()
		}
		_ = other.Process.Kill()
		_ = other.Wait()
		if !waited {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("fixture command did not finish cleanup")
			}
		}
	})
	for range 4 {
		_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
		connection, err := listener.Accept()
		if err != nil {
			t.Fatal("Go process fixture did not initialize:", err)
		}
		var hello struct {
			Role string
			PID  int
		}
		_ = connection.SetDeadline(time.Now().Add(time.Second))
		if err := json.NewDecoder(connection).Decode(&hello); err != nil || hello.PID <= 1 || connections[hello.Role] != nil {
			_ = connection.Close()
			t.Fatal("invalid fixture process identity")
		}
		connections[hello.Role] = connection
	}
	for _, role := range []string{"parent", "child", "grandchild", "unrelated"} {
		if !frontendBrowserFixtureResponds(connections[role]) {
			t.Fatalf("fixture %s was not alive before cleanup", role)
		}
	}
	started := time.Now()
	switch mode {
	case "cancel":
		cancel()
	case "deadline":
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("deadline fixture was cancelled without reaching its deadline")
		}
		started = time.Now()
	case "parent-exit", "shared-output":
		_, _ = connections["parent"].Write([]byte{'X'})
	case "nonzero-exit":
		_, _ = connections["parent"].Write([]byte{'E'})
	}
	select {
	case waitResult = <-done:
		waited = true
	case <-time.After(5 * time.Second):
		t.Fatal("owned tree or inherited output pipes exceeded cleanup budget")
	}
	if cmd.WaitDelay != frontendBrowserDrainDelay {
		t.Error("browser output drain does not have the shared finite deadline")
	}
	expectClean := paced && (mode == "parent-exit" || mode == "shared-output")
	if expectClean && waitResult != nil {
		t.Fatalf("controlled parent exit failed after owned tree cleanup: %v", waitResult)
	}
	if !expectClean && waitResult == nil {
		t.Error("cancelled or unclean parent exit was reported as success")
	}
	if errors.Is(waitResult, errFrontendBrowserCleanup) {
		t.Fatalf("owned process cleanup was not confirmed: %v", waitResult)
	}
	if !paced && mode == "parent-exit" && !errors.Is(waitResult, exec.ErrWaitDelay) {
		t.Errorf("inherited output pipe did not report its drain deadline: %v", waitResult)
	}
	if paced && (expectClean || mode == "nonzero-exit") {
		errOutput := stderr.String()
		if mode == "shared-output" {
			errOutput = stdout.String()
		}
		if !strings.Contains(stdout.String(), "fixture-parent-stdout-end") || !strings.Contains(errOutput, "fixture-parent-stderr-end") {
			t.Error("parent output was truncated during owned descendant cleanup")
		}
	}
	if mode == "nonzero-exit" {
		var exit *exec.ExitError
		if !errors.As(waitResult, &exit) || exit.ExitCode() != 7 {
			t.Errorf("nonzero parent exit was lost: %v", waitResult)
		}
	}
	for _, role := range []string{"parent", "child", "grandchild"} {
		if frontendBrowserFixtureResponds(connections[role]) {
			t.Errorf("owned %s survived %s", role, mode)
		}
	}
	if !frontendBrowserFixtureResponds(connections["unrelated"]) {
		t.Error("cleanup stopped an unrelated fixture process")
	}
	t.Logf("owned parent/child/grandchild stopped; unrelated process alive; cleanup_ms=%d", time.Since(started).Milliseconds())
}

func frontendBrowserFixtureResponds(connection net.Conn) bool {
	if connection == nil {
		return false
	}
	_ = connection.SetDeadline(time.Now().Add(time.Second))
	if _, err := connection.Write([]byte{'P'}); err != nil {
		return false
	}
	var value [1]byte
	_, err := io.ReadFull(connection, value[:])
	return err == nil && value[0] == 'P'
}

func TestFrontendBrowserProcessStartFailureAndEarlyCancellation(t *testing.T) {
	for _, mode := range []string{"missing-executable", "already-cancelled", "paced-missing-executable", "paced-already-cancelled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			executable := filepath.Join(t.TempDir(), "missing-browser-executable")
			if strings.HasSuffix(mode, "already-cancelled") {
				var err error
				executable, err = os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				cancel()
			}
			cmd := exec.CommandContext(ctx, executable)
			runner := runFrontendBrowserCommand
			if strings.HasPrefix(mode, "paced-") {
				runner = runFrontendBrowserPacedCommand
			}
			if err := runner(cmd); err == nil || cmd.Process != nil {
				t.Fatal("unstarted fixture reported success or created a process")
			}
		})
	}
}

func TestFrontendBrowserProcessCleanExit(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestFrontendBrowserProcessFixture$")
	if err := runFrontendBrowserCommand(cmd); err != nil {
		t.Fatalf("clean browser fixture exit failed: %v", err)
	}
}

func TestFrontendBrowserProcessCancellationRacesStart(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for index := range 8 {
		ctx, cancel := context.WithCancel(t.Context())
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestFrontendBrowserProcessFixture$")
		var ready sync.WaitGroup
		ready.Add(1)
		done := make(chan error, 1)
		runner := runFrontendBrowserCommand
		if index >= 4 {
			runner = runFrontendBrowserPacedCommand
		}
		go func() { ready.Done(); done <- runner(cmd) }()
		ready.Wait()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("early cancellation did not release process ownership")
		}
	}
}

func TestFrontendBrowserPacedPipeDrainDeadline(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	output, err := newFrontendBrowserOwnedOutput(io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// This fixture is deliberately outside the paced runner's owned tree. Its
	// descendants really inherit both descriptors; draining must not kill them
	// or pretend that closing a read end established EOF.
	cmd := exec.Command(executable, "-test.run=^TestFrontendBrowserProcessFixture$")
	cmd.Env = frontendBrowserFixtureEnv(listener.Addr().String(), "parent")
	cmd.Stdout, cmd.Stderr = output.pipes[0].writer, output.pipes[1].writer
	startErr := cmd.Start()
	closeErr := output.closeWriters()
	if startErr != nil {
		_ = output.drain()
		t.Fatal(startErr)
	}
	connections := map[string]net.Conn{}
	var waited, drained bool
	t.Cleanup(func() {
		for _, connection := range connections {
			_ = connection.SetDeadline(time.Now().Add(time.Second))
			_, _ = connection.Write([]byte{'X'})
			_ = connection.Close()
		}
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		if !drained {
			_ = output.drain()
		}
	})
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	for range 3 {
		_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
		connection, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		var hello struct {
			Role string
			PID  int
		}
		_ = connection.SetDeadline(time.Now().Add(time.Second))
		if json.NewDecoder(connection).Decode(&hello) != nil || hello.PID <= 1 || connections[hello.Role] != nil {
			_ = connection.Close()
			t.Fatal("invalid inherited-pipe fixture identity")
		}
		connections[hello.Role] = connection
	}
	if _, err := connections["parent"].Write([]byte{'X'}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	waited = true
	started := time.Now()
	err = output.drain()
	drained = true
	elapsed := time.Since(started)
	if !errors.Is(err, exec.ErrWaitDelay) || elapsed < frontendBrowserDrainDelay || elapsed >= 2*frontendBrowserDrainDelay {
		t.Fatalf("two inherited pipes did not share the finite drain deadline: err=%v duration=%v", err, elapsed)
	}
	for _, role := range []string{"child", "grandchild"} {
		if !frontendBrowserFixtureResponds(connections[role]) {
			t.Errorf("draining interfered with the unowned %s", role)
		}
	}
	// drain returned only after both copy goroutines published their result.
	t.Logf("retained descendant writers preserved failure; both copies stopped; drain_ms=%d", elapsed.Milliseconds())
}

func TestFrontendBrowserPacedCloseHandshake(t *testing.T) {
	for _, mode := range []string{"acknowledged", "disconnect-after-send", "disconnect-before-send", "retirement-rejected", "internal-cancel-after-send"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newFrontendBrowserCDPFixture(t)
			ctx, cancel := context.WithCancel(fixture.ctx)
			defer cancel()
			var exit frontendBrowserPacedExit
			done := make(chan error, 1)
			go func() { done <- exit.close(ctx, fixture.client, "owned-target") }()
			retire := fixture.next(t, "Target.closeTarget")
			var params struct {
				Target string `json:"targetId"`
			}
			if json.Unmarshal(retire.Params, &params) != nil || params.Target != "owned-target" {
				t.Fatal("retirement did not bind the owned target")
			}
			if mode == "disconnect-before-send" {
				// Hold dispatch until the retirement reply and socket closure are
				// both observed. A preceding successful retirement is insufficient.
				fixture.client.write <- struct{}{}
				fixture.reply(t, retire, map[string]bool{"success": true})
				_ = fixture.socket.Close()
				<-fixture.client.closed
				<-fixture.client.write
			} else {
				fixture.reply(t, retire, map[string]bool{"success": mode != "retirement-rejected"})
				closeRequest := fixture.next(t, "Browser.close")
				switch mode {
				case "disconnect-after-send":
					_ = fixture.socket.Close()
				case "internal-cancel-after-send":
					cancel()
				default:
					fixture.reply(t, closeRequest, struct{}{})
				}
			}
			var retireErr error
			select {
			case retireErr = <-done:
			case <-fixture.ctx.Done():
				t.Fatal("controlled close handshake did not finish")
			}
			err := errors.Join(retireErr, exit.result(nil, nil))
			wantSuccess := mode == "acknowledged" || mode == "disconnect-after-send" || mode == "internal-cancel-after-send"
			if (err == nil) != wantSuccess {
				t.Fatalf("unexpected controlled-close result: %v", err)
			}
			if wantSuccess {
				for _, failure := range []struct{ parent, process error }{
					{parent: context.Canceled}, {parent: context.DeadlineExceeded},
					{process: exec.ErrWaitDelay}, {process: errFrontendBrowserCleanup},
				} {
					if exit.result(failure.parent, failure.process) == nil {
						t.Fatal("controlled close swallowed parent cancellation, failed drain or cleanup")
					}
				}
			}
		})
	}
	if (frontendBrowserPacedExit{}).result(nil, nil) == nil || (frontendBrowserPacedExit{targetRetired: true}).result(nil, nil) == nil {
		t.Fatal("clean parent exit without an actual close dispatch became success")
	}
}

func TestFrontendBrowserPacedClosePreservesQueuedRejection(t *testing.T) {
	for _, mode := range []string{"rejected", "foreign-session"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newFrontendBrowserCDPFixture(t)
			var exit frontendBrowserPacedExit
			exit.targetRetired = true
			done := make(chan struct{})
			go func() {
				exit.closeErr = fixture.client.callDispatched(fixture.ctx, "", "Browser.close", struct{}{}, nil, func() {
					exit.closeSent = true
					// Force reply and closed to be ready before the call selects.
					<-fixture.client.closed
				})
				close(done)
			}()
			request := fixture.next(t, "Browser.close")
			if mode == "rejected" {
				fixture.send(t, map[string]any{"id": request.ID, "error": map[string]any{"code": -1, "message": "PRIVATE_CLOSE_FAILURE"}})
			} else {
				fixture.send(t, map[string]any{"id": request.ID, "sessionId": "foreign", "result": struct{}{}})
			}
			_ = fixture.socket.Close()
			select {
			case <-done:
			case <-fixture.ctx.Done():
				t.Fatal("queued close reply did not finish")
			}
			if exit.closeErr == nil || errors.Is(exit.closeErr, errFrontendBrowserCDPClosed) || exit.result(nil, nil) == nil || strings.Contains(exit.closeErr.Error(), "PRIVATE_CLOSE_FAILURE") {
				t.Fatal("socket closure hid a received rejection or exposed its private message")
			}
		})
	}
}
