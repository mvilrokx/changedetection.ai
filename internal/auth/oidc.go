package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"changedetection/internal/store/db"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// LoginCookie carries a login's state, nonce, PKCE verifier and the page to return to, from StartLogin to
// FinishLogin. They aren't secret from the person's own browser; the cookie only proves the callback answers a login
// that started there.
const LoginCookie = "login"

// loginLife is how long someone may take at the login server.
const loginLife = 10 * time.Minute

// oidcClient talks to the OpenID Connect server. It reads the server's configuration at the first login, not at
// start-up, so the app starts while the server is down.
type oidcClient struct {
	issuer, clientID, clientSecret, redirectURL string
	client                                      *http.Client

	mu sync.Mutex
	p  *oidc.Provider
}

func (c *oidcClient) provider(ctx context.Context) (*oidc.Provider, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.p != nil {
		return c.p, nil
	}
	p, err := oidc.NewProvider(c.context(ctx), c.issuer)
	if err != nil {
		return nil, err
	}
	c.p = p
	return p, nil
}

// context makes go-oidc and oauth2 use the client's timeouts.
func (c *oidcClient) context(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, c.client)
}

func (c *oidcClient) config(p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     c.clientID,
		ClientSecret: c.clientSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  c.redirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "email"},
	}
}

func (a *Authenticator) unreachable(err error) *RefusalError {
	a.log.Error("auth: reach the OpenID Connect server", "issuer", a.cfg.Issuer, "err", err)
	return &RefusalError{
		Status: http.StatusBadGateway,
		Message: "The login server, " + a.cfg.Issuer + ", can't be reached. Try again in a moment. " +
			"If it keeps happening, the app's log has the details.",
	}
}

// StartLogin returns the login server's URL to send the person to, and the login cookie to set first. next is the
// page to return to afterwards.
func (a *Authenticator) StartLogin(ctx context.Context, next string) (string, *http.Cookie, error) {
	p, err := a.oidc.provider(ctx)
	if err != nil {
		return "", nil, a.unreachable(err)
	}
	state, nonce, verifier := randomToken(), randomToken(), oauth2.GenerateVerifier()
	value := strings.Join(
		[]string{state, nonce, verifier, base64.RawURLEncoding.EncodeToString([]byte(LocalPath(next)))},
		".",
	)
	cookie := a.cookie(LoginCookie, value, int(loginLife.Seconds()))
	authURL := a.oidc.config(p).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	return authURL, cookie, nil
}

// loginRefusal is a login that failed for a reason the person can act on by logging in again.
func loginRefusal(message string) *RefusalError {
	return &RefusalError{Status: http.StatusBadRequest, Message: message}
}

// FinishLogin checks the login server's answer at the callback and starts a session. It returns the session cookie
// and the page to return to.
func (a *Authenticator) FinishLogin(r *http.Request) (*http.Cookie, string, error) {
	ctx := r.Context()
	c, err := r.Cookie(LoginCookie)
	if err != nil {
		return nil, "", loginRefusal(
			"The login took more than 10 minutes, or started in another browser. Log in again.",
		)
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 4 { //nolint:mnd // state, nonce, verifier and next.
		return nil, "", loginRefusal("The login's cookie is damaged. Log in again.")
	}
	state, nonce, verifier := parts[0], parts[1], parts[2]
	next, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return nil, "", loginRefusal("The login's cookie is damaged. Log in again.")
	}
	query := r.URL.Query()
	if e := query.Get("error"); e != "" {
		return nil, "", loginRefusal(strings.TrimSpace("The login server refused the login: " + e + ". " +
			query.Get("error_description")))
	}
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 {
		return nil, "", loginRefusal(
			"The login server's answer doesn't match the login that started here. Log in again.",
		)
	}
	email, err := a.verifiedEmail(ctx, query.Get("code"), nonce, verifier)
	if err != nil {
		return nil, "", err
	}
	u, err := a.resolve(ctx, email)
	if err != nil {
		return nil, "", err
	}
	token, now := randomToken(), a.now()
	if err = a.q.DeleteExpiredSessions(ctx, ts(now)); err != nil {
		return nil, "", fmt.Errorf("auth: delete the expired sessions: %w", err)
	}
	if err = a.q.CreateSession(ctx, db.CreateSessionParams{
		TokenHash: hashToken(token), UserID: u.ID, ExpiresAt: ts(now.Add(sessionLife)),
	}); err != nil {
		return nil, "", fmt.Errorf("auth: store the session: %w", err)
	}
	a.log.InfoContext(ctx, "auth: logged in", "email", email)
	return a.cookie(SessionCookie, token, int(sessionLife.Seconds())), string(next), nil
}

// verifiedEmail trades the code for tokens, checks the ID token, and returns the person's email. The email must be
// verified, since anyone who could set an unverified one could take over that person's monitors.
func (a *Authenticator) verifiedEmail(ctx context.Context, code, nonce, verifier string) (string, error) {
	p, err := a.oidc.provider(ctx)
	if err != nil {
		return "", a.unreachable(err)
	}
	octx := a.oidc.context(ctx)
	token, err := a.oidc.config(p).Exchange(octx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", a.badAnswer("trade the code for tokens", err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return "", a.badAnswer("read the ID token", errors.New("the token response has no id_token"))
	}
	idToken, err := p.Verifier(&oidc.Config{ClientID: a.cfg.ClientID}).Verify(octx, raw)
	if err != nil {
		return "", a.badAnswer("verify the ID token", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonce)) != 1 {
		return "", a.badAnswer("verify the ID token", errors.New("its nonce isn't this login's"))
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
	}
	if err = idToken.Claims(&claims); err != nil {
		return "", a.badAnswer("read the ID token's claims", err)
	}
	email, verified := claims.Email, claims.EmailVerified == true || claims.EmailVerified == "true"
	// Some servers, such as Authelia, keep the email out of the ID token and give it only at the userinfo endpoint.
	if email == "" {
		info, err := p.UserInfo(octx, oauth2.StaticTokenSource(token))
		if err != nil {
			return "", a.badAnswer("ask for the person's email", err)
		}
		if info.Subject != idToken.Subject {
			return "", a.badAnswer("ask for the person's email", errors.New("the userinfo is about someone else"))
		}
		email, verified = info.Email, info.EmailVerified
	}
	email, ok = NormalEmail(email)
	if !ok {
		return "", loginRefusal("The login server didn't send your email address. " +
			"Check that the app's client there may use the email scope.")
	}
	if !verified {
		return "", loginRefusal("The login server hasn't confirmed that " + email + " is your email address, " +
			"so the app can't tell who you are. Mark it as verified there, then log in again.")
	}
	return email, nil
}

func (a *Authenticator) badAnswer(step string, err error) *RefusalError {
	a.log.Error("auth: "+step, "issuer", a.cfg.Issuer, "err", err)
	return &RefusalError{
		Status:  http.StatusBadGateway,
		Message: "The login didn't work: the app couldn't " + step + ". The app's log has the details.",
	}
}

// Logout ends r's session, if it has one.
func (a *Authenticator) Logout(r *http.Request) error {
	c, err := r.Cookie(SessionCookie)
	if errors.Is(err, http.ErrNoCookie) {
		return nil
	}
	if err := a.q.DeleteSession(r.Context(), hashToken(c.Value)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("auth: delete the session: %w", err)
	}
	return nil
}

// ExpiredCookie removes the cookie name.
func (a *Authenticator) ExpiredCookie(name string) *http.Cookie { return a.cookie(name, "", -1) }

// cookie is a cookie that scripts can't read, and that other sites' requests carry only when they send the person
// here. The login cookie goes only to the login's own paths.
//
//nolint:gosec // Secure follows PUBLIC_URL: browsers drop Secure cookies over plain HTTP, so an HTTP install couldn't log in.
func (a *Authenticator) cookie(name, value string, maxAge int) *http.Cookie {
	path := "/"
	if name == LoginCookie {
		path = "/auth/"
	}
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.cfg.PublicURL.Scheme == "https",
		SameSite: http.SameSiteLaxMode,
	}
}

// LocalPath returns next when it is a path on this app, and "/" otherwise, so a login can't send the person to
// another site.
func LocalPath(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/"
	}
	return next
}
