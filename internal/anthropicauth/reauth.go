package anthropicauth

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/greenthread-ai/klaudia/pkg/api"
)

// reauth keeps a running session signed in. The credential used to be read
// once, at startup: when Claude Code (or another Klaudia) replaced the stored
// sign-in, every later request of an open session failed with a 401 until it
// was restarted, though a fresh process read the new one and worked.
//
// On a 401 it reads the stored credential again, as startup does — which also
// refreshes an OAuth session that has expired — and, if that gives a different
// one, sends the request once more with it. Later requests use it from the
// start. A credential that has not changed is not retried: the API's answer
// stands and the user sees it.
//
// It never changes the kind of credential. Going from a subscription sign-in
// to an API key, or back, changes who pays; that is a restart's decision.
type reauth struct {
	resolve func() (api.Credential, error)
	// settle is how long to wait before a second look at an OAuth store that
	// gave the same token: another process may be between rotating the tokens
	// and writing them back.
	settle time.Duration

	mu   sync.Mutex
	cred api.Credential
}

func newReauth(cred api.Credential) *reauth {
	return &reauth{cred: cred, resolve: ResolveCredential, settle: time.Second}
}

func (r *reauth) current() api.Credential {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cred
}

// replace returns a credential to use instead of failed, or false when there
// is none. Requests that fail together (sub-agents share the client) make one
// lookup: the rest find the credential already replaced.
func (r *reauth) replace(req *http.Request, failed api.Credential) (api.Credential, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cred != failed {
		return r.cred, true
	}
	for attempt := 0; ; attempt++ {
		next, err := r.resolve()
		if err == nil && next != failed && next.IsOAuth() == failed.IsOAuth() {
			r.cred = next
			return next, true
		}
		if attempt > 0 || !failed.IsOAuth() || strings.TrimSpace(os.Getenv("ANTHROPIC_AUTH_TOKEN")) != "" {
			return api.Credential{}, false
		}
		select {
		case <-time.After(r.settle):
		case <-req.Context().Done():
			return api.Credential{}, false
		}
	}
}

// middleware is the SDK hook every request passes through.
func (r *reauth) middleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	cred := r.current()
	authorize(req, cred)
	res, err := next(req)
	if err != nil || res == nil || res.StatusCode != http.StatusUnauthorized {
		return res, err
	}
	if req.Body != nil && req.GetBody == nil {
		return res, err // the body is spent and cannot be sent again
	}
	fresh, ok := r.replace(req, cred)
	if !ok {
		return res, err
	}
	again := req.Clone(req.Context())
	if req.GetBody != nil {
		body, berr := req.GetBody()
		if berr != nil {
			return res, err
		}
		again.Body = body
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)) // so the connection can be reused
	_ = res.Body.Close()
	authorize(again, fresh)
	return next(again)
}

// authorize puts cred on req the way the SDK does.
func authorize(req *http.Request, cred api.Credential) {
	if cred.IsOAuth() {
		req.Header.Set("Authorization", "Bearer "+cred.AuthToken)
		return
	}
	if cred.APIKey != "" {
		req.Header.Set("X-Api-Key", cred.APIKey)
	}
}
