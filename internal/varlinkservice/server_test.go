package varlinkservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frostyard/std/reporter"
	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

const updateCall = `{"method":"org.frostyard.Updex.UpdateFeatures","parameters":{"allowInteractiveAuthentication":true}}`

// waitLimit only ends a test that hangs.
const waitLimit = 20 * time.Second

// socketDir returns a directory for sockets. Its path is short and plain: a
// socket address has room for 108 bytes, and t.TempDir() contains the test name.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "varlink")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// socketPair returns both ends of an accepted unix connection.
func socketPair(t *testing.T) (client, server *net.UnixConn) {
	t.Helper()
	listener, err := net.Listen("unix", filepath.Join(socketDir(t), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	c, err := net.Dial("unix", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); _ = s.Close() })
	return c.(*net.UnixConn), s.(*net.UnixConn)
}

type testClient struct {
	t    *testing.T
	conn *net.UnixConn
	in   *bufio.Reader
	done chan error // the result of Serve
	log  *bytes.Buffer
}

// serve starts s on a new connection. An operation that the test does not expect
// fails it. The caller is user 1000 unless the test identifies another one.
func serve(t *testing.T, ctx context.Context, s *Service) *testClient {
	t.Helper()
	client, server := socketPair(t)
	c := &testClient{t: t, conn: client, in: bufio.NewReader(client), done: make(chan error, 1), log: &bytes.Buffer{}}
	s.Log = log.New(c.log, "", 0)
	if s.identify == nil {
		s.identify = func(*net.UnixConn) (*peer, error) { return &peer{pidfd: -1, pid: 42, uid: 1000}, nil }
	}
	if s.Update == nil {
		s.Update = func(context.Context) ([]updex.UpdateFeaturesResult, error) {
			t.Error("the update ran")
			return nil, nil
		}
	}
	if s.Enable == nil {
		s.Enable = func(_ context.Context, feature string, _ updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
			t.Errorf("%s was enabled", feature)
			return &updex.FeatureActionResult{}, nil
		}
	}
	if s.Disable == nil {
		s.Disable = func(_ context.Context, feature string, _ updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
			t.Errorf("%s was disabled", feature)
			return &updex.FeatureActionResult{}, nil
		}
	}
	go func() {
		err := s.Serve(ctx, server)
		_ = server.Close()
		c.done <- err
	}()
	return c
}

func (c *testClient) send(message string) {
	c.t.Helper()
	if _, err := c.conn.Write(append([]byte(message), 0)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testClient) receive() (errorName, parameters string) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(waitLimit))
	data, err := c.in.ReadBytes(0)
	if err != nil {
		c.t.Fatalf("no reply: %v", err)
	}
	var r struct {
		Error      string
		Parameters json.RawMessage
	}
	if err := json.Unmarshal(data[:len(data)-1], &r); err != nil {
		c.t.Fatalf("reply %q: %v", data, err)
	}
	return r.Error, string(r.Parameters)
}

func (c *testClient) wait() error {
	c.t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(waitLimit):
		c.t.Fatal("the service did not end")
		return nil
	}
}

func allow(context.Context, *peer, string, bool) error { return nil }

func TestUpdateIsRefusedWithoutPermission(t *testing.T) {
	answer := func(err error) func(context.Context, *peer, string, bool) error {
		return func(context.Context, *peer, string, bool) error { return err }
	}
	tests := []struct {
		name      string
		authorize func(context.Context, *peer, string, bool) error
		identify  func(*net.UnixConn) (*peer, error)
		want      string
	}{
		{name: "denied", authorize: answer(errDenied), want: "org.varlink.service.PermissionDenied"},
		{name: "password needed", authorize: answer(errNeedsInteraction), want: "io.systemd.InteractiveAuthenticationRequired"},
		{name: "polkit cannot be asked", authorize: answer(errors.New("no bus")), want: "org.varlink.service.PermissionDenied"},
		{
			name:      "caller not identified",
			authorize: allow,
			identify:  func(*net.UnixConn) (*peer, error) { return nil, errors.New("no pidfd") },
			want:      "org.varlink.service.PermissionDenied",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := serve(t, t.Context(), &Service{authorize: test.authorize, identify: test.identify})
			c.send(updateCall)
			if name, parameters := c.receive(); name != test.want || parameters != "{}" {
				t.Errorf("reply = %s %s, want %s {}", name, parameters, test.want)
			}
			_ = c.conn.Close()
			if err := c.wait(); err != nil {
				t.Errorf("Serve = %v", err)
			}
			if !strings.Contains(c.log.String(), "nothing was changed") {
				t.Errorf("the log does not say that nothing was changed:\n%s", c.log)
			}
		})
	}
}

func TestRootIsNotAsked(t *testing.T) {
	c := serve(t, t.Context(), &Service{
		identify: func(*net.UnixConn) (*peer, error) { return &peer{pidfd: -1, uid: 0}, nil },
		authorize: func(context.Context, *peer, string, bool) error {
			t.Error("polkit was asked about root")
			return errDenied
		},
		Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) { return nil, nil },
	})
	c.send(updateCall)
	if name, parameters := c.receive(); name != "" || parameters != `{"features":[]}` {
		t.Errorf("reply = %s %s", name, parameters)
	}
}

func TestInteractionIsOffUnlessTheCallAllowsIt(t *testing.T) {
	for parameters, want := range map[string]bool{
		``:                 false,
		`,"parameters":{}`: false,
		`,"parameters":{"allowInteractiveAuthentication":null}`:  false,
		`,"parameters":{"allowInteractiveAuthentication":false}`: false,
		`,"parameters":{"allowInteractiveAuthentication":true}`:  true,
	} {
		t.Run(parameters, func(t *testing.T) {
			got := make(chan bool, 1)
			c := serve(t, t.Context(), &Service{authorize: func(_ context.Context, _ *peer, _ string, interactive bool) error {
				got <- interactive
				return errDenied
			}})
			c.send(`{"method":"org.frostyard.Updex.UpdateFeatures"` + parameters + `}`)
			c.receive()
			if interactive := <-got; interactive != want {
				t.Errorf("interactive = %v, want %v", interactive, want)
			}
		})
	}
}

func TestUpdateReplies(t *testing.T) {
	results := []updex.UpdateFeaturesResult{{
		Feature: "docker",
		Results: []updex.UpdateResult{{Component: "docker", Version: "29.1", Downloaded: true, Installed: true, Linked: true}},
	}}
	const features = `"features":[{"feature":"docker","results":[{"component":"docker","version":"29.1","downloaded":true,"installed":true,"linked":true}]}]`
	tests := []struct {
		name           string
		results        []updex.UpdateFeaturesResult
		err            error
		wantError      string
		wantParameters string
	}{
		{name: "updated", results: results, wantParameters: `{` + features + `}`},
		{name: "nothing enabled", wantParameters: `{"features":[]}`},
		{
			name: "activation incomplete", results: results, err: fmt.Errorf("refresh: %w", sysext.ErrActivationIncomplete),
			wantError:      "org.frostyard.Updex.ActivationIncomplete",
			wantParameters: `{` + features + `,"message":"The activation of the extensions did not finish. A restart may finish it. The system log has the details."}`,
		},
		{
			name: "failed", results: results, err: errors.New("sysext refresh failed: exit status 1"),
			wantError:      "org.frostyard.Updex.UpdateFailed",
			wantParameters: `{` + features + `,"message":"` + textFailed + `"}`,
		},
		{
			name: "failed before the first feature", err: errors.New("bad config"),
			wantError:      "org.frostyard.Updex.UpdateFailed",
			wantParameters: `{"features":[],"message":"` + textFailed + `"}`,
		},
		{
			name: "refresh needed but not decided", err: fmt.Errorf("%w: cannot check docker", updex.ErrRefreshUnchecked),
			wantError:      "org.frostyard.Updex.UpdateFailed",
			wantParameters: `{"features":[],"message":"` + textRefreshUnchecked + `"}`,
		},
		{
			name: "another operation runs", err: fmt.Errorf("%w (lock file /run/updex/lock)", updex.ErrBusy),
			wantError: "org.frostyard.Updex.OperationInProgress", wantParameters: `{}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := serve(t, t.Context(), &Service{
				authorize: allow,
				Update:    func(context.Context) ([]updex.UpdateFeaturesResult, error) { return test.results, test.err },
			})
			c.send(updateCall)
			name, parameters := c.receive()
			if name != test.wantError || parameters != test.wantParameters {
				t.Errorf("reply = %q %s\nwant    %q %s", name, parameters, test.wantError, test.wantParameters)
			}
		})
	}
}

// TestRepliesHideErrorTexts: the caller may be any local user, and the SDK's
// texts have paths and source URLs of this system. The journal has the paths,
// but no URL.
func TestRepliesHideErrorTexts(t *testing.T) {
	const secret = "open /etc/private.conf: https://user:password@example.org/x"
	failed := func(class fault.Class) updex.UpdateResult {
		return updex.UpdateResult{Component: "docker", Version: "29.1", Error: secret, ErrorClass: string(class)}
	}
	const tooOld = "refresh skipped: docker needs image >= 20261201 (running image 20261101)"
	tests := []struct {
		name, refreshSkipped string
		component            updex.UpdateResult
		err                  error
		wantComponent        string
		wantRefreshSkipped   string
		wantMessage          string
	}{
		{name: "network", component: failed(fault.Network), err: errors.New(secret), wantComponent: "the source could not be reached or did not answer in time", wantMessage: textComponents},
		{name: "http status", component: failed(fault.HTTPStatus), err: errors.New(secret), wantComponent: "the source answered with an error", wantMessage: textComponents},
		{name: "signature", component: failed(fault.Signature), err: errors.New(secret), wantComponent: "the signature could not be verified", wantMessage: textComponents},
		{name: "checksum", component: failed(fault.Checksum), err: errors.New(secret), wantComponent: "the file does not match its checksum", wantMessage: textComponents},
		{name: "disk space", component: failed(fault.DiskSpace), err: errors.New(secret), wantComponent: "the disk is full", wantMessage: textComponents},
		{name: "link", component: failed(fault.Link), err: errors.New(secret), wantComponent: "the extension could not be linked", wantMessage: textComponents},
		{name: "config", component: failed(fault.Config), err: errors.New(secret), wantComponent: "the configuration is not valid", wantMessage: textComponents},
		{name: "other", component: failed(fault.Other), err: errors.New(secret), wantComponent: "the component could not be updated", wantMessage: textComponents},
		{name: "not linked", component: failed(""), err: errors.New(secret), wantComponent: "not linked: another component of this feature failed", wantMessage: textComponents},
		{
			name: "no source reached", component: failed(fault.Network), err: fmt.Errorf("%s: %w", secret, updex.ErrSourcesUnreachable),
			wantComponent: "the source could not be reached or did not answer in time", wantMessage: textUnreachable,
		},
		{name: "whole update", component: updex.UpdateResult{Component: "docker"}, err: errors.New(secret), wantMessage: textFailed},
		{name: "refresh check failed", refreshSkipped: "refresh skipped: cannot check docker: " + secret + "; it takes effect at the next boot", component: updex.UpdateResult{Component: "docker"}, wantRefreshSkipped: textRefreshSkipped},
		{name: "running image unknown", refreshSkipped: "refresh skipped: docker needs image >= 20261201 (running image unknown); it takes effect at the next boot", component: updex.UpdateResult{Component: "docker"}, err: fmt.Errorf("%w: %s", updex.ErrRefreshUnchecked, secret), wantRefreshSkipped: textRefreshSkipped, wantMessage: textRefreshUnchecked},
		{name: "running image too old", refreshSkipped: tooOld + "; it takes effect at the next boot", component: updex.UpdateResult{Component: "docker"}, wantRefreshSkipped: tooOld},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			results := []updex.UpdateFeaturesResult{{Feature: "docker", Results: []updex.UpdateResult{test.component}, RefreshSkipped: test.refreshSkipped}}
			c := serve(t, t.Context(), &Service{
				authorize: allow,
				Update:    func(context.Context) ([]updex.UpdateFeaturesResult, error) { return results, test.err },
			})
			c.send(updateCall)
			_, parameters := c.receive()
			for _, private := range []string{"private.conf", "password"} {
				if strings.Contains(parameters, private) {
					t.Errorf("the client gets %q: %s", private, parameters)
				}
			}
			var got updateReply
			if err := json.Unmarshal([]byte(parameters), &got); err != nil {
				t.Fatal(err)
			}
			if component := got.Features[0].Results[0]; component.Error != test.wantComponent || component.Version != test.component.Version {
				t.Errorf("component = %+v, want the error %q", component, test.wantComponent)
			}
			if got.Features[0].RefreshSkipped != test.wantRefreshSkipped || got.Message != test.wantMessage {
				t.Errorf("refresh_skipped = %q, message = %q\nwant %q, %q", got.Features[0].RefreshSkipped, got.Message, test.wantRefreshSkipped, test.wantMessage)
			}
			_ = c.conn.Close()
			_ = c.wait()
			if test.err != nil && !strings.Contains(c.log.String(), "open /etc/private.conf: [URL removed]") {
				t.Errorf("the log has no cause:\n%s", c.log)
			}
			if test.component.Error != "" && !strings.Contains(c.log.String(), "docker/docker: "+test.wantComponent) {
				t.Errorf("the log does not say what happened to the component:\n%s", c.log)
			}
			if strings.Contains(c.log.String(), "password") || strings.Contains(c.log.String(), "example.org") {
				t.Errorf("the log has the URL:\n%s", c.log)
			}
			if results[0].Results[0].Error != test.component.Error {
				t.Error("the results of the update were changed in place")
			}
		})
	}
}

// TestNoURLReachesTheJournal uses the errors that net/url and net/http make
// from a source URL with a password, and both ways to the journal.
func TestNoURLReachesTheJournal(t *testing.T) {
	texts := []string{
		"debug: downloading https://user:secret@example.org/x?token=secret → /var/lib/x",
		"warning: https://user:se cret@example.org",
	}
	for _, source := range []string{
		"https://user:secret@example.org:1/x?token=secret", "https://user:se cret@example.org/x", "https://user:secret#@example.org/x",
		"https://user:%secret@example.org/x", "user:secret@example.org/x", "HTTPS://user:\"secret@example.org/x",
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, source, nil)
		if err == nil {
			client := http.Client{Transport: refuse{}}
			_, err = client.Do(request) //nolint:bodyclose // refuse returns no response
		}
		if err == nil {
			t.Fatalf("no error for %s", source)
		}
		texts = append(texts, fmt.Sprintf("failed to download: %v\ndocker/compose: %v", err, err))
	}
	var journal bytes.Buffer
	r := NewReporter(reporter.NewTextReporter(&journal))
	for _, text := range texts {
		journal.Reset()
		r.Message("%s", text)
		r.MessagePlain("%s", text)
		r.Warning("%s", text)
		c := serve(t, t.Context(), &Service{authorize: allow, Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) {
			return nil, errors.New(text)
		}})
		c.send(updateCall)
		c.receive()
		_ = c.conn.Close()
		_ = c.wait()
		for _, got := range []string{journal.String(), c.log.String()} {
			if strings.Contains(got, "cret") || strings.Contains(got, "example.org") || !strings.Contains(got, "[URL removed]") {
				t.Errorf("journal of %q:\n%s", text, got)
			}
		}
	}
	if got := redact("open /etc/x: permission denied"); got != "open /etc/x: permission denied" {
		t.Errorf("a text without a URL is now %q", got)
	}
}

// refuse is a transport that repeats the URL in its error.
type refuse struct{}

func (refuse) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("refused by %s", r.URL)
}

// ActivationIncomplete is only for an update without a failed component.
func TestFailedComponentIsNotOnlyAnIncompleteActivation(t *testing.T) {
	c := serve(t, t.Context(), &Service{authorize: allow, Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) {
		return []updex.UpdateFeaturesResult{{Feature: "docker", Results: []updex.UpdateResult{
				{Component: "docker", Installed: true},
				{Component: "compose", Error: "no space", ErrorClass: string(fault.DiskSpace)},
			}}},
			errors.Join(errors.New("one or more components failed to update"), fmt.Errorf("refresh: %w", sysext.ErrActivationIncomplete))
	}})
	c.send(updateCall)
	name, parameters := c.receive()
	if name != errUpdateFailed || !strings.Contains(parameters, `"message":"`+textBoth+`"`) {
		t.Errorf("reply = %s %s, want %s with %q", name, parameters, errUpdateFailed, textBoth)
	}
}

// Any user can connect, so a client that does nothing must not keep a process.
func TestSilentClientsAreDropped(t *testing.T) {
	const limit = 50 * time.Millisecond
	t.Run("sends nothing", func(t *testing.T) {
		c := serve(t, t.Context(), &Service{messageLimit: limit})
		if err := c.wait(); err == nil || !strings.Contains(err.Error(), "no complete varlink message") {
			t.Errorf("Serve = %v", err)
		}
	})
	t.Run("sends a part again and again", func(t *testing.T) {
		c := serve(t, t.Context(), &Service{messageLimit: limit})
		go func() {
			for {
				if _, err := c.conn.Write([]byte("a")); err != nil {
					return
				}
				time.Sleep(limit / 10)
			}
		}()
		if err := c.wait(); err == nil || !strings.Contains(err.Error(), "no complete varlink message") {
			t.Errorf("Serve = %v", err)
		}
	})
	t.Run("does not read", func(t *testing.T) {
		// The client sends calls until its own buffer is full, so only the
		// limit on the reply can end the service.
		c := serve(t, t.Context(), &Service{messageLimit: limit})
		go func() {
			for {
				if _, err := c.conn.Write([]byte(`{"method":"org.varlink.service.GetInfo"}` + "\x00")); err != nil {
					return
				}
			}
		}()
		if err := c.wait(); err == nil || !strings.Contains(err.Error(), "did not take the reply") {
			t.Errorf("Serve = %v", err)
		}
	})
	t.Run("may wait longer for the update", func(t *testing.T) {
		c := serve(t, t.Context(), &Service{messageLimit: limit, authorize: allow, Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) {
			time.Sleep(3 * limit)
			return nil, nil
		}})
		c.send(updateCall)
		if name, _ := c.receive(); name != "" {
			t.Errorf("reply = %s", name)
		}
	})
}

// polkit's yes and the end of the connection can come together. The socket
// itself decides, not a watcher that may still sleep.
func TestClientLeavesTogetherWithThePermission(t *testing.T) {
	for range 200 {
		var c *testClient
		ready := make(chan struct{})
		c = serve(t, t.Context(), &Service{authorize: func(context.Context, *peer, string, bool) error {
			<-ready
			_ = c.conn.Close()
			return nil
		}})
		c.send(updateCall)
		close(ready)
		if err := c.wait(); err != nil {
			t.Fatalf("Serve = %v", err)
		}
		if t.Failed() {
			return
		}
	}
}

func TestClientLeavesWhileThePasswordQuestionIsOpen(t *testing.T) {
	asked, cancelled := make(chan struct{}), make(chan struct{})
	c := serve(t, t.Context(), &Service{authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
		close(asked)
		select {
		case <-ctx.Done():
			close(cancelled)
			return ctx.Err()
		case <-time.After(waitLimit):
			return nil
		}
	}})
	c.send(updateCall)
	<-asked
	_ = c.conn.Close()
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
	select {
	case <-cancelled:
	default:
		t.Error("the question was not cancelled")
	}
}

// A person can answer in the same moment in which the client goes away.
func TestClientLeavesBeforeTheAnswerArrives(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	c := serve(t, t.Context(), &Service{authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
		close(asked)
		<-ctx.Done()
		<-answer
		return nil
	}})
	c.send(updateCall)
	<-asked
	_ = c.conn.Close()
	close(answer)
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
}

func TestStartedUpdateFinishesWithoutTheClient(t *testing.T) {
	started, finish, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	c := serve(t, t.Context(), &Service{
		authorize: allow,
		Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
			close(started)
			<-finish
			// A cancellation needs a moment to arrive, if there is one.
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
			finished <- ctx.Err()
			return nil, nil
		},
	})
	c.send(updateCall)
	<-started
	_ = c.conn.Close()
	close(finish)
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
	if err := <-finished; err != nil {
		t.Errorf("the update was cancelled: %v", err)
	}
}

// A client may end its sending side and still wait for the reply.
func TestClientThatOnlyStopsSendingGetsTheReply(t *testing.T) {
	c := serve(t, t.Context(), &Service{
		authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
				return nil
			}
		},
		Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) { return nil, nil },
	})
	c.send(updateCall)
	if err := c.conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if name, parameters := c.receive(); name != "" || parameters != `{"features":[]}` {
		t.Errorf("reply = %s %s", name, parameters)
	}
}

func TestTheTimeLimitStartsAfterPermission(t *testing.T) {
	c := serve(t, t.Context(), &Service{
		authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
			if deadline, ok := ctx.Deadline(); ok {
				t.Errorf("the password question has a time limit: %v", deadline)
			}
			return nil
		},
		Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
			deadline, ok := ctx.Deadline()
			if left := time.Until(deadline); !ok || left > 5*time.Minute || left < 4*time.Minute {
				t.Errorf("the update may still run for %v (limited: %v), want 5 minutes", left, ok)
			}
			return nil, nil
		},
	})
	c.send(updateCall)
	c.receive()
}

func TestStopEndsAnIdleServiceAndAnOpenQuestion(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		c := serve(t, ctx, &Service{})
		stop()
		if err := c.wait(); err != nil {
			t.Errorf("Serve = %v", err)
		}
	})
	t.Run("question open", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		c := serve(t, ctx, &Service{authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
			stop()
			<-ctx.Done()
			return ctx.Err()
		}})
		c.send(updateCall)
		if err := c.wait(); err != nil {
			t.Errorf("Serve = %v", err)
		}
	})
}

// TestStopOfARunningUpdateGivesNoReply: the stop also ends the downloads, so
// the update returns, and the service must not answer with that result.
func TestStopOfARunningUpdateGivesNoReply(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	c := serve(t, ctx, &Service{authorize: allow, Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
		stop()
		return nil, ctx.Err()
	}})
	c.send(updateCall)
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(waitLimit))
	if reply, err := io.ReadAll(c.in); err != nil || len(reply) > 0 {
		t.Errorf("the client got %q (%v), want only the end of the connection", reply, err)
	}
	if journal := c.log.String(); !strings.Contains(journal, "The service was stopped") {
		t.Errorf("journal:\n%s", journal)
	}
}

func TestInvalidCalls(t *testing.T) {
	tests := []struct{ name, call, wantError, wantParameters string }{
		{"unknown option", `{"method":"org.frostyard.Updex.UpdateFeatures","parameters":{"dryRun":true}}`, "org.varlink.service.InvalidParameter", `{"parameter":"dryRun"}`},
		{"wrong type", `{"method":"org.frostyard.Updex.UpdateFeatures","parameters":{"allowInteractiveAuthentication":"yes"}}`, "org.varlink.service.InvalidParameter", `{"parameter":"allowInteractiveAuthentication"}`},
		{"parameters are no object", `{"method":"org.frostyard.Updex.UpdateFeatures","parameters":[1]}`, "org.varlink.service.InvalidParameter", `{"parameter":"parameters"}`},
		{"unknown method", `{"method":"org.frostyard.Updex.RollbackFeature"}`, "org.varlink.service.MethodNotFound", `{"method":"org.frostyard.Updex.RollbackFeature"}`},
		{"no feature to enable", `{"method":"org.frostyard.Updex.EnableFeature"}`, "org.varlink.service.InvalidParameter", `{"parameter":"feature"}`},
		{"no feature to disable", `{"method":"org.frostyard.Updex.DisableFeature","parameters":{"feature":null}}`, "org.varlink.service.InvalidParameter", `{"parameter":"feature"}`},
		{"feature is a path", `{"method":"org.frostyard.Updex.EnableFeature","parameters":{"feature":"../docker"}}`, "org.varlink.service.InvalidParameter", `{"parameter":"feature"}`},
		{"feature adds a line to the journal", `{"method":"org.frostyard.Updex.DisableFeature","parameters":{"feature":"docker\nx"}}`, "org.varlink.service.InvalidParameter", `{"parameter":"feature"}`},
		{"enable has no force", `{"method":"org.frostyard.Updex.EnableFeature","parameters":{"feature":"docker","force":true}}`, "org.varlink.service.InvalidParameter", `{"parameter":"force"}`},
		{"no choice of the component", `{"method":"org.frostyard.Updex.DisableFeature","parameters":{"feature":"docker","component":"x"}}`, "org.varlink.service.InvalidParameter", `{"parameter":"component"}`},
		{"now is no bool", `{"method":"org.frostyard.Updex.DisableFeature","parameters":{"feature":"docker","now":"yes"}}`, "org.varlink.service.InvalidParameter", `{"parameter":"now"}`},
		{"unknown interface", `{"method":"org.example.Foo.Bar"}`, "org.varlink.service.InterfaceNotFound", `{"interface":"org.example.Foo"}`},
		{"no method", `{}`, "org.varlink.service.InterfaceNotFound", `{"interface":""}`},
		{"description of an unknown interface", `{"method":"org.varlink.service.GetInterfaceDescription","parameters":{"interface":"org.example.Foo"}}`, "org.varlink.service.InterfaceNotFound", `{"interface":"org.example.Foo"}`},
		{"description of nothing", `{"method":"org.varlink.service.GetInterfaceDescription"}`, "org.varlink.service.InvalidParameter", `{"parameter":"interface"}`},
		{"description of a number", `{"method":"org.varlink.service.GetInterfaceDescription","parameters":{"interface":1}}`, "org.varlink.service.InvalidParameter", `{"parameter":"interface"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := serve(t, t.Context(), &Service{authorize: func(context.Context, *peer, string, bool) error {
				t.Error("polkit was asked")
				return errDenied
			}})
			c.send(test.call)
			if name, parameters := c.receive(); name != test.wantError || parameters != test.wantParameters {
				t.Errorf("reply = %s %s, want %s %s", name, parameters, test.wantError, test.wantParameters)
			}
		})
	}
}

func TestBrokenMessagesEndTheConnection(t *testing.T) {
	for name, message := range map[string]string{
		"not JSON":        "hello\x00",
		"cut off":         `{"method":`,
		"longer than 64K": strings.Repeat("a", 65<<10),
	} {
		t.Run(name, func(t *testing.T) {
			c := serve(t, t.Context(), &Service{})
			// The service may close the connection during the write.
			_, _ = io.WriteString(c.conn, message)
			if name == "cut off" {
				_ = c.conn.CloseWrite()
			}
			if err := c.wait(); err == nil {
				t.Error("Serve = nil, want an error for the journal")
			}
		})
	}
}

func TestSeveralCallsOnOneConnection(t *testing.T) {
	updates := 0
	c := serve(t, t.Context(), &Service{Version: "9.9", authorize: allow, Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) {
		updates++
		return nil, nil
	}})
	// The oneway call gets no reply, so the next message answers GetInfo.
	c.send(strings.Replace(updateCall, `{"method"`, `{"oneway":true,"method"`, 1) + "\x00" + `{"method":"org.varlink.service.GetInfo"}`)
	name, parameters := c.receive()
	const want = `{"interfaces":["org.frostyard.Updex","org.varlink.service"],"product":"updex","url":"https://github.com/frostyard/updex","vendor":"Frostyard","version":"9.9"}`
	if name != "" || parameters != want {
		t.Errorf("GetInfo = %s %s\nwant %s", name, parameters, want)
	}
	if updates != 1 {
		t.Errorf("the update ran %d times, want 1", updates)
	}
}
