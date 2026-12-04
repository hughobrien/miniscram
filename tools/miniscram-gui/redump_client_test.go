package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseRedumpLoginForm(t *testing.T) {
	html := `
<form action="./ucp.php?mode=login" method="post" id="login">
	<input type="hidden" name="redirect" value="./ucp.php?mode=login&amp;redirect=ignored" />
	<input type="hidden" name="creation_time" value="1796337789" />
	<input type="hidden" name="form_token" value="tok123" />
	<input type="hidden" name="sid" value="sid456" />
	<input type="hidden" name="redirect" value="app.php/oidc/authorize?response_type=code&amp;client_id=vgindex-app" />
</form>`
	ct, ft, sid, redir, ok := parseRedumpLoginForm(html)
	if !ok {
		t.Fatal("parseRedumpLoginForm ok=false")
	}
	if ct != "1796337789" || ft != "tok123" || sid != "sid456" {
		t.Fatalf("got ct=%q ft=%q sid=%q", ct, ft, sid)
	}
	wantRedir := "app.php/oidc/authorize?response_type=code&client_id=vgindex-app"
	if redir != wantRedir {
		t.Fatalf("redirect = %q, want %q", redir, wantRedir)
	}
}

func newMockOIDCRedumpServer(t *testing.T, wantUser, wantPass string, captured *struct{ user, pass, redir string }) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodGet:
			http.Redirect(w, r, "/app.php/oidc/authorize?response_type=code&client_id=vgindex-app", http.StatusSeeOther)
		case r.URL.Path == "/app.php/oidc/authorize" && r.Method == http.MethodGet:
			http.SetCookie(w, &http.Cookie{Name: "phpbb3_dy138_sid", Value: "sid123", Path: "/"})
			http.Redirect(w, r, "/ucp.php?mode=login&redirect=app.php%2Foidc%2Fauthorize", http.StatusFound)
		case r.URL.Path == "/ucp.php" && r.URL.Query().Get("mode") == "login" && r.Method == http.MethodGet:
			fmt.Fprint(w, `
<form action="./ucp.php?mode=login" method="post">
	<input type="hidden" name="redirect" value="./ucp.php?mode=login" />
	<input type="hidden" name="creation_time" value="1796337789" />
	<input type="hidden" name="form_token" value="tok123" />
	<input type="hidden" name="sid" value="sid123" />
	<input type="hidden" name="redirect" value="app.php/oidc/authorize?response_type=code&amp;client_id=vgindex-app" />
</form>`)
		case r.URL.Path == "/ucp.php" && r.URL.Query().Get("mode") == "login" && r.Method == http.MethodPost:
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm: %v", err)
			}
			u := r.Form.Get("username")
			p := r.Form.Get("password")
			if captured != nil {
				captured.user = u
				captured.pass = p
				captured.redir = r.Form.Get("redirect")
			}
			if u != wantUser || p != wantPass {
				fmt.Fprint(w, `<div class="error">Invalid username or password.</div>`)
				return
			}
			http.Redirect(w, r, "/auth/oidc/callback?code=abc", http.StatusFound)
		case r.URL.Path == "/auth/oidc/callback":
			http.SetCookie(w, &http.Cookie{Name: "session_id", Value: "sess-ok", Path: "/"})
			http.Redirect(w, r, "/", http.StatusSeeOther)
		case r.URL.Path == "/":
			fmt.Fprint(w, `<title>Home - redump.info</title>`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestRedumpClient_LoginSuccess(t *testing.T) {
	username, password := redumpTestCreds(t)
	var captured struct{ user, pass, redir string }
	srv := newMockOIDCRedumpServer(t, username, password, &captured)
	defer srv.Close()

	c := newRedumpClient(srv.URL, srv.URL)
	c.loginDelay = 0
	if err := c.Login(username, password); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if captured.user != username || captured.pass != password {
		t.Fatalf("posted credentials = %q/%q", captured.user, captured.pass)
	}
	if captured.redir != "app.php/oidc/authorize?response_type=code&client_id=vgindex-app" {
		t.Fatalf("posted redirect = %q", captured.redir)
	}
}

func TestRedumpClient_LoginRejected(t *testing.T) {
	username, password := redumpTestCreds(t)
	srv := newMockOIDCRedumpServer(t, username, password, nil)
	defer srv.Close()

	c := newRedumpClient(srv.URL, srv.URL)
	c.loginDelay = 0
	if err := c.Login(username, "wrong-password"); err == nil {
		t.Fatal("Login with wrong password succeeded, want error")
	}
}

func TestRedumpClient_SearchAuthenticatedAndAnonymous(t *testing.T) {
	username, password := redumpTestCreds(t)
	srv := http.NewServeMux()
	srv.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app.php/oidc/authorize", http.StatusSeeOther)
	})
	srv.HandleFunc("/app.php/oidc/authorize", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ucp.php?mode=login", http.StatusFound)
	})
	srv.HandleFunc("/ucp.php", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `
<input type="hidden" name="creation_time" value="1" />
<input type="hidden" name="form_token" value="tok" />
<input type="hidden" name="sid" value="sid" />
<input type="hidden" name="redirect" value="app.php/oidc/authorize" />`)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "session_id", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	srv.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>Home - redump.info</title>`)
	})
	srv.HandleFunc("/discs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch q {
		case "public-hash":
			http.Redirect(w, r, "/disc/25966", http.StatusSeeOther)
		case "restricted-hash":
			if _, err := r.Cookie("session_id"); err != nil {
				fmt.Fprint(w, `<title>Discs - redump.info</title>`)
				return
			}
			http.Redirect(w, r, "/disc/47784", http.StatusSeeOther)
		default:
			fmt.Fprint(w, `<title>Discs - redump.info</title>`)
		}
	})
	srv.HandleFunc("/disc/25966", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>Half-Life &amp; Opposing Force - redump.info</title>`)
	})
	srv.HandleFunc("/disc/47784", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>Fallout 4 - Featured Music Selections - redump.info</title>`)
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	anon := newRedumpClient(ts.URL, ts.URL)
	if e := anon.Fetch("public-hash"); e.State != "found" || e.Title != "Half-Life & Opposing Force" {
		t.Fatalf("anon public = %+v", e)
	}
	if e := anon.Fetch("restricted-hash"); e.State != "miss" {
		t.Fatalf("anon restricted = %+v, want miss", e)
	}
	if e := anon.Fetch("missing-hash"); e.State != "miss" {
		t.Fatalf("anon missing = %+v, want miss", e)
	}

	auth := newRedumpClient(ts.URL, ts.URL)
	auth.loginDelay = 0
	if err := auth.Login(username, password); err != nil {
		t.Fatalf("Login: %v", err)
	}
	e := auth.Fetch("restricted-hash")
	if e.State != "found" || e.Title != "Fallout 4 - Featured Music Selections" {
		t.Fatalf("auth restricted = %+v", e)
	}
}

func TestRedumpClient_ParsesTrackSHA1sFromDiscPage(t *testing.T) {
	html := `
<html><head><title>Tetris - redump.info</title></head>
<body>
<table>
<tr><th>#</th><th>SHA-1</th></tr>
<tr><td>1</td><td>4b4e16b627b847a7452e7f32b6c009128bc7ab29</td></tr>
<tr><td>2</td><td>607bcfd29adcd6cd7beaba8ba7fef8ce6eb1536f</td></tr>
<tr><td>3</td><td>d46e85945d49ad60ede55cc557f26d964ea555ac</td></tr>
</table>
</body></html>`

	got := parseRedumpDiscSHA1s(html)
	want := []string{
		"4b4e16b627b847a7452e7f32b6c009128bc7ab29",
		"607bcfd29adcd6cd7beaba8ba7fef8ce6eb1536f",
		"d46e85945d49ad60ede55cc557f26d964ea555ac",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sha1s = %v, want %v", got, want)
	}
}

func TestRedumpClient_FetchHTTPErrorReturnsErr(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		c := newRedumpClient(srv.URL, srv.URL)
		e := c.Fetch("abc")
		srv.Close()
		if e.State != "err" {
			t.Errorf("HTTP %d: State = %q, want err", code, e.State)
		}
	}
}
