package anthropicauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/greenthread-ai/klaudia/pkg/api"
)

// reauthServer accepts only good and answers 401 to anything else, as the API
// does for a revoked token. It records each request's credential and body.
type reauthServer struct {
	*httptest.Server
	mu     sync.Mutex
	seen   []string
	bodies []string
}

func newReauthServer(t *testing.T, good string) *reauthServer {
	s := &reauthServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		if got == "" {
			got = r.Header.Get("X-Api-Key")
		}
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen, s.bodies = append(s.seen, got), append(s.bodies, string(body))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if got != good {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"OAuth access token has been revoked."}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","content":[],"model":"x","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *reauthServer) send(r *reauth, start api.Credential) error {
	opts := []option.RequestOption{option.WithBaseURL(s.URL), option.WithMaxRetries(0), option.WithMiddleware(r.middleware)}
	if start.IsOAuth() {
		opts = append(opts, option.WithAuthToken(start.AuthToken))
	} else {
		opts = append(opts, option.WithAPIKey(start.APIKey))
	}
	c := anthropic.NewClient(opts...)
	_, err := c.Beta.Messages.New(context.Background(), anthropic.BetaMessageNewParams{
		Model: "x", MaxTokens: 1,
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("hello"))},
	})
	return err
}

func clearAuthEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
}

func TestReauthPicksUpAReplacedSignIn(t *testing.T) {
	clearAuthEnv(t)
	s := newReauthServer(t, "Bearer new")
	old := api.Credential{AuthToken: "old"}
	r := newReauth(old)
	r.resolve = func() (api.Credential, error) { return api.Credential{AuthToken: "new"}, nil }
	for range 2 {
		if err := s.send(r, old); err != nil {
			t.Fatal(err)
		}
	}
	// The second request starts with the new token: no second 401.
	if len(s.seen) != 3 || s.seen[0] != "Bearer old" || s.seen[1] != "Bearer new" || s.seen[2] != "Bearer new" {
		t.Errorf("credentials sent = %q", s.seen)
	}
	if s.bodies[0] == "" || s.bodies[0] != s.bodies[1] {
		t.Errorf("the retry's body differs: %q then %q", s.bodies[0], s.bodies[1])
	}
}

func TestReauthLeavesTheErrorWhenNothingChanged(t *testing.T) {
	clearAuthEnv(t)
	for name, c := range map[string]struct {
		start, stored api.Credential
		lookups       int32
	}{
		"same token":        {api.Credential{AuthToken: "old"}, api.Credential{AuthToken: "old"}, 2},
		"same key":          {api.Credential{APIKey: "old"}, api.Credential{APIKey: "old"}, 1},
		"sign-in to a key":  {api.Credential{AuthToken: "old"}, api.Credential{APIKey: "new"}, 2},
		"a key to a signin": {api.Credential{APIKey: "old"}, api.Credential{AuthToken: "new"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := newReauthServer(t, "nothing")
			var lookups atomic.Int32
			r := newReauth(c.start)
			r.settle = 0
			r.resolve = func() (api.Credential, error) { lookups.Add(1); return c.stored, nil }
			if err := s.send(r, c.start); err == nil {
				t.Error("no error for a rejected sign-in")
			}
			if len(s.seen) != 1 {
				t.Errorf("sent %d requests, want 1: %q", len(s.seen), s.seen)
			}
			if lookups.Load() != c.lookups {
				t.Errorf("looked %d times, want %d", lookups.Load(), c.lookups)
			}
		})
	}
}

// A new sign-in that is rejected too ends there: one retry, not a loop.
func TestReauthRetriesOnce(t *testing.T) {
	clearAuthEnv(t)
	s := newReauthServer(t, "nothing")
	old := api.Credential{AuthToken: "old"}
	r := newReauth(old)
	r.resolve = func() (api.Credential, error) { return api.Credential{AuthToken: "new"}, nil }
	if err := s.send(r, old); err == nil || len(s.seen) != 2 {
		t.Errorf("err = %v after %d requests, want an error after 2", err, len(s.seen))
	}
}

// Another process can be between rotating the tokens and storing them.
func TestReauthLooksAgainForATokenBeingWritten(t *testing.T) {
	clearAuthEnv(t)
	s := newReauthServer(t, "Bearer new")
	old := api.Credential{AuthToken: "old"}
	r := newReauth(old)
	r.settle = 0
	n := 0
	r.resolve = func() (api.Credential, error) {
		if n++; n == 1 {
			return old, nil
		}
		return api.Credential{AuthToken: "new"}, nil
	}
	if err := s.send(r, old); err != nil {
		t.Fatal(err)
	}
}

// Sub-agents share the client: failing together, they look once.
func TestReauthLooksOnceForRequestsThatFailTogether(t *testing.T) {
	clearAuthEnv(t)
	s := newReauthServer(t, "Bearer new")
	old := api.Credential{AuthToken: "old"}
	var lookups atomic.Int32
	r := newReauth(old)
	r.resolve = func() (api.Credential, error) { lookups.Add(1); return api.Credential{AuthToken: "new"}, nil }
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := s.send(r, old); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if lookups.Load() != 1 {
		t.Errorf("looked %d times, want 1", lookups.Load())
	}
}

// The real client has it wired in: the --login store's key is replaced while
// the client is open.
func TestNewClientPicksUpANewLoginKey(t *testing.T) {
	clearAuthEnv(t)
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	if _, err := SaveLoginKey("old"); err != nil {
		t.Fatal(err)
	}
	cred, err := ResolveCredential()
	if err != nil {
		t.Fatal(err)
	}
	s := newReauthServer(t, "new")
	c := NewClient(cred, s.URL, api.Tuning{})
	if _, err := SaveLoginKey("new"); err != nil {
		t.Fatal(err)
	}
	_, _ = c.ListModels(context.Background()) // the fake's reply is not a model list
	if len(s.seen) != 2 || s.seen[0] != "old" || s.seen[1] != "new" {
		t.Errorf("credentials sent = %q, want old then new", s.seen)
	}
}
