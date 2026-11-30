package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// googleScopes are requested by --authorize. One refresh token covers Gmail
// IMAP and Drive. The full drive scope is needed to trash files fetchbox did
// not create.
var googleScopes = []string{
	"https://mail.google.com/",
	"https://www.googleapis.com/auth/drive",
}

const (
	keychainOAuthSecret = "fetchbox:oauth2:secret"
	keychainOAuthToken  = "fetchbox:oauth2:token"
)

// googleOAuthConfig builds the oauth2 config for cfg, looking up the client
// secret by username.
func googleOAuthConfig(cfg *OAuth2Config, username string) (*oauth2.Config, error) {
	if cfg == nil {
		return nil, errors.New("missing oauth2 block")
	}
	clientSecret, err := getSecret(cfg.ClientSecretEnv, keychainOAuthSecret, username)
	if err != nil {
		return nil, fmt.Errorf("client secret: %w", err)
	}
	return &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     google.Endpoint,
		Scopes:       googleScopes,
	}, nil
}

// googleTokenSource returns an auto-refreshing token source for username.
func googleTokenSource(cfg *OAuth2Config, username string) (oauth2.TokenSource, error) {
	oauthCfg, err := googleOAuthConfig(cfg, username)
	if err != nil {
		return nil, err
	}
	refreshToken, err := getSecret(cfg.RefreshTokenEnv, keychainOAuthToken, username)
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	return oauthCfg.TokenSource(context.Background(), &oauth2.Token{
		RefreshToken: refreshToken,
	}), nil
}

func gmailAccessToken(cfg *OAuth2Config, username string) (string, error) {
	ts, err := googleTokenSource(cfg, username)
	if err != nil {
		return "", err
	}
	t, err := ts.Token()
	if err != nil {
		return "", err
	}
	return t.AccessToken, nil
}

// googleAccount is one (OAuth client, Google account) pair to authorize.
type googleAccount struct {
	username string
	oauth2   *OAuth2Config
}

// googleAccounts returns the distinct oauth2 accounts in cfg, mailboxes first.
func googleAccounts(cfg *Config) []googleAccount {
	var accts []googleAccount
	seen := map[string]bool{}
	add := func(username string, oc *OAuth2Config) {
		if oc == nil {
			return
		}
		key := oc.ClientID + "\x00" + username
		if seen[key] {
			return
		}
		seen[key] = true
		accts = append(accts, googleAccount{username: username, oauth2: oc})
	}
	for _, mb := range cfg.Mailboxes {
		if mb.Auth == "oauth2" {
			add(mb.Username, mb.OAuth2)
		}
	}
	for _, d := range cfg.Drives {
		add(d.Username, d.OAuth2)
	}
	return accts
}

// authorize runs the OAuth consent flow for every oauth2 account in cfg and
// stores (macOS Keychain) or prints the resulting refresh tokens.
func authorize(cfg *Config) error {
	accts := googleAccounts(cfg)
	if len(accts) == 0 {
		return errors.New("no oauth2 mailboxes or drives in config")
	}

	// Resolve client secrets first: on macOS getSecret may prompt on stdin,
	// which must happen before the redirect-paste reader takes stdin over.
	confs := make([]*oauth2.Config, len(accts))
	for i, a := range accts {
		c, err := googleOAuthConfig(a.oauth2, a.username)
		if err != nil {
			return fmt.Errorf("%s: %w", a.username, err)
		}
		confs[i] = c
	}

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	for i, a := range accts {
		token, err := authorizeAccount(confs[i], a.username, lines, os.Stderr)
		if err != nil {
			return fmt.Errorf("%s: %w", a.username, err)
		}
		if err := storeSecret(keychainOAuthToken, a.username, token); err == nil {
			fmt.Fprintf(os.Stderr, "Stored refresh token for %s in the Keychain.\n", a.username)
			if a.oauth2.RefreshTokenEnv != "" && os.Getenv(a.oauth2.RefreshTokenEnv) != "" {
				fmt.Fprintf(os.Stderr, "warning: %s is set and overrides the Keychain; update or unset it.\n",
					a.oauth2.RefreshTokenEnv)
			}
		} else {
			name := a.oauth2.RefreshTokenEnv
			if name == "" {
				name = "REFRESH_TOKEN"
			}
			fmt.Fprintf(os.Stderr, "Refresh token for %s (put it in your .env):\n", a.username)
			fmt.Printf("%s=%s\n", name, token)
		}
	}
	return nil
}

// authorizeAccount runs one loopback consent flow and returns the refresh
// token. The code arrives either on the loopback listener or, when the
// browser can't reach it (e.g. fetchbox runs in a container), as the
// redirected URL pasted on lines.
func authorizeAccount(conf *oauth2.Config, username string, lines <-chan string, out io.Writer) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()

	c := *conf
	c.RedirectURL = "http://" + ln.Addr().String() + "/"

	state, err := randomState()
	if err != nil {
		return "", err
	}
	verifier := oauth2.GenerateVerifier()
	authURL := authCodeURL(&c, state, verifier, username)

	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, err := parseRedirect(r.URL, state)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		} else {
			fmt.Fprintln(w, "fetchbox: authorization received. You can close this window.")
		}
		select {
		case results <- result{code, err}:
		default:
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	fmt.Fprintf(out, "\nAuthorize %s by opening this URL:\n\n%s\n\n", username, authURL)
	fmt.Fprintln(out, "If the browser can't reach the redirect page, paste its URL here and press Enter.")
	openURL(authURL)

	var code string
	select {
	case r := <-results:
		if r.err != nil {
			return "", r.err
		}
		code = r.code
	case line := <-lines:
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil {
			return "", fmt.Errorf("parse pasted URL: %w", err)
		}
		if code, err = parseRedirect(u, state); err != nil {
			return "", err
		}
	}

	tok, err := c.Exchange(context.Background(), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", fmt.Errorf("exchange code: %w", err)
	}
	if tok.RefreshToken == "" {
		return "", errors.New("no refresh token returned; revoke fetchbox's access in your Google account and retry")
	}
	return tok.RefreshToken, nil
}

// authCodeURL builds the consent URL: offline access, forced consent so a
// refresh token is always issued, and PKCE.
func authCodeURL(c *oauth2.Config, state, verifier, username string) string {
	return c.AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("login_hint", username),
	)
}

// parseRedirect extracts the authorization code from the OAuth redirect URL.
func parseRedirect(u *url.URL, state string) (string, error) {
	q := u.Query()
	if e := q.Get("error"); e != "" {
		return "", fmt.Errorf("authorization denied: %s", e)
	}
	if q.Get("state") != state {
		return "", errors.New("state mismatch in redirect")
	}
	code := q.Get("code")
	if code == "" {
		return "", errors.New("no code in redirect")
	}
	return code, nil
}

func randomState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
