package browser

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// loginApp is a two-page app that only a browser which really clicks and types
// can get through. The form is built by script and the inputs are read from
// state kept by input listeners, the way React keeps them, so assigning
// el.value would leave the state empty and the login would fail. The sign-in
// control is a div with a click handler and role=button, which is common and
// which a form submit would not reach.
const loginApp = `<!doctype html><html><head><title>Sign in</title></head><body>
<div id="app"></div>
<script>
const state = {email: '', password: '', region: 'us'};
const app = document.getElementById('app');
app.innerHTML =
  '<label>Email <input id="email" value="old@example.com"></label>' +
  '<label>Password <input id="pw" type="password"></label>' +
  '<label>Region <select id="region"><option value="us">United States</option><option value="au">Australia</option></select></label>' +
  '<div role="button" tabindex="0" id="go">Sign in</div>' +
  '<a href="/help">Help</a>';
const email = document.getElementById('email');
state.email = email.value;
email.addEventListener('input', e => state.email = e.target.value);
document.getElementById('pw').addEventListener('input', e => state.password = e.target.value);
document.getElementById('region').addEventListener('change', e => state.region = e.target.value);
document.getElementById('go').addEventListener('click', () => {
  location.href = '/done?email=' + encodeURIComponent(state.email) +
    '&ok=' + (state.password === 's3cret!' ? 1 : 0) + '&region=' + state.region;
});
</script></body></html>`

func loginServer() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/done" {
			q := r.URL.Query()
			fmt.Fprintf(w, `<!doctype html><title>Dashboard</title><h1>Welcome %s ok=%s region=%s</h1><button>Log out</button>`,
				q.Get("email"), q.Get("ok"), q.Get("region"))
			return
		}
		_, _ = w.Write([]byte(loginApp))
	})
}

func find(t *testing.T, els []Element, role, name string) Element {
	t.Helper()
	for _, el := range els {
		if el.Role == role && strings.Contains(el.Name, name) {
			return el
		}
	}
	t.Fatalf("no %s %q among %+v", role, name, els)
	return Element{}
}

func TestLiveLoginByClickAndType(t *testing.T) {
	e, base := chromeServing(t, loginServer())
	if err := e.Navigate(base + "/"); err != nil {
		t.Fatal(err)
	}
	els, _, err := e.Elements()
	if err != nil {
		t.Fatal(err)
	}
	email := find(t, els, "textbox", "Email")
	pw := find(t, els, "textbox", "Password")
	region := find(t, els, "combobox", "Region")
	signIn := find(t, els, "button", "Sign in")
	help := find(t, els, "link", "Help")
	if !pw.Password {
		t.Errorf("password field not marked: %+v", pw)
	}
	if !strings.HasSuffix(help.Href, "/help") {
		t.Errorf("link href = %q", help.Href)
	}
	if email.Value != "old@example.com" {
		t.Errorf("prefilled value = %q", email.Value)
	}

	// Replaces the prefilled value rather than appending to it.
	if err := e.Type(email.Ref, TypeOptions{Text: "maya@atlas.example"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Type(pw.Ref, TypeOptions{Text: "s3cret!"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Type(region.Ref, TypeOptions{Text: "Australia"}); err != nil {
		t.Fatal(err)
	}
	// The password's value is never reported, even once typed.
	if els, _, err = e.Elements(); err != nil {
		t.Fatal(err)
	}
	if got := find(t, els, "textbox", "Password"); got.Value != "" {
		t.Errorf("password value reported: %q", got.Value)
	}
	if err := e.Click(find(t, els, "button", "Sign in").Ref); err != nil {
		t.Fatal(err)
	}

	snap, err := e.Snapshot(false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Markdown, "Welcome maya@atlas.example ok=1 region=au") {
		t.Fatalf("login did not go through; page: %s %q", snap.URL, snap.Markdown)
	}

	// The ref from before the navigation must not resolve on the new page.
	if err := e.Click(signIn.Ref); err == nil {
		t.Fatal("a ref from the previous page still clicked")
	}
}

func TestLiveSelectReportsOptions(t *testing.T) {
	e, base := chromeServing(t, loginServer())
	if err := e.Navigate(base + "/"); err != nil {
		t.Fatal(err)
	}
	els, _, err := e.Elements()
	if err != nil {
		t.Fatal(err)
	}
	err = e.Type(find(t, els, "combobox", "Region").Ref, TypeOptions{Text: "Narnia"})
	if err == nil || !strings.Contains(err.Error(), `"Australia"`) {
		t.Fatalf("want an error listing the options, got %v", err)
	}
}

func TestRefsRequireASnapshot(t *testing.T) {
	e := NewEngine(t.Context(), Options{})
	b := &Browser{}
	if _, err := e.lookupRef(b, "e1"); err == nil || !strings.Contains(err.Error(), "BrowserSnapshot") {
		t.Fatalf("no listing yet: %v", err)
	}
	e.refs = refTable{browser: &Browser{}, nodes: map[string]Element{"e1": {Ref: "e1"}}}
	if _, err := e.lookupRef(b, "e1"); !errors.Is(err, ErrStaleRef) {
		t.Fatalf("refs from another browser: %v", err)
	}
	if _, err := e.lookupRef(b, "e9"); err == nil || !strings.Contains(err.Error(), "unknown ref") {
		t.Fatalf("unknown ref: %v", err)
	}
}
