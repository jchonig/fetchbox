package main

import (
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestAuthCodeURL(t *testing.T) {
	c := &oauth2.Config{
		ClientID:    "cid",
		Endpoint:    oauth2.Endpoint{AuthURL: "https://accounts.example.com/auth"},
		Scopes:      googleScopes,
		RedirectURL: "http://127.0.0.1:1234/",
	}
	u, err := url.Parse(authCodeURL(c, "st", oauth2.GenerateVerifier(), "me@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if got := q.Get("scope"); got != strings.Join(googleScopes, " ") {
		t.Errorf("scope = %q", got)
	}
	for k, want := range map[string]string{
		"access_type":           "offline",
		"prompt":                "consent",
		"code_challenge_method": "S256",
		"login_hint":            "me@example.com",
		"state":                 "st",
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if q.Get("code_challenge") == "" {
		t.Error("missing code_challenge")
	}
}

func TestParseRedirect(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1234/?state=st&code=abc")
	if code, err := parseRedirect(u, "st"); err != nil || code != "abc" {
		t.Errorf("got %q, %v", code, err)
	}
	if _, err := parseRedirect(u, "other"); err == nil {
		t.Error("expected state mismatch error")
	}
	u, _ = url.Parse("http://127.0.0.1:1234/?state=st&error=access_denied")
	if _, err := parseRedirect(u, "st"); err == nil {
		t.Error("expected denial error")
	}
}

func TestGoogleAccountsDedupes(t *testing.T) {
	oc := &OAuth2Config{ClientID: "cid"}
	cfg := &Config{
		Mailboxes: []Mailbox{
			{Username: "me@gmail.com", Auth: "oauth2", OAuth2: oc},
			{Username: "proton@proton.me"},
		},
		Drives: []Drive{
			{Username: "me@gmail.com", OAuth2: oc},
			{Username: "other@gmail.com", OAuth2: oc},
		},
	}
	accts := googleAccounts(cfg)
	if len(accts) != 2 || accts[0].username != "me@gmail.com" || accts[1].username != "other@gmail.com" {
		t.Errorf("accounts = %+v", accts)
	}
}
