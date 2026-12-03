// Package auth says who sends each request to the UI. With login off, everyone is the local user. With login on,
// either a login proxy names each person in a header, or each person logs in at an OpenID Connect server. The app
// never sees a password. People are known by their email, and the ones in ADMIN_EMAILS are admins.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

type Mode string

const (
	ModeOff    Mode = "off"
	ModeHeader Mode = "header"
	ModeOIDC   Mode = "oidc"
)

type Config struct {
	Mode Mode
	// PublicURL is where people open the app, such as https://monitor.example.com. Login needs it: the OpenID Connect
	// server sends people back to it, and a proxy sends its Host.
	PublicURL *url.URL
	// AdminEmails are the people who may change the shared budget, in lower case.
	AdminEmails []string
	// EmailHeader is the header in which the login proxy names the person, such as Remote-Email.
	EmailHeader string
	// TrustedProxies are the addresses the login proxy connects from. The app refuses requests from anywhere else,
	// since they could name anyone in the header.
	TrustedProxies []netip.Prefix
	// Issuer is the OpenID Connect server, and ClientID and ClientSecret are the app's client there.
	Issuer, ClientID, ClientSecret string
}

// User is the person a request comes from.
type User struct {
	ID int64
	// Email is empty for the local user.
	Email string
	Admin bool
}

type userKey struct{}

func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserFrom returns the user that [WithUser] stored. Every UI request has one, so a missing user is a bug.
func UserFrom(ctx context.Context) User {
	u, ok := ctx.Value(userKey{}).(User)
	if !ok {
		panic("auth: the request has no user")
	}
	return u
}

// ErrNotLoggedIn means the request has no valid session, so the person needs to log in.
var ErrNotLoggedIn = errors.New("auth: not logged in")

// RefusalError is a request the app won't serve. Message tells the person why, and Status is the HTTP status to answer.
type RefusalError struct {
	Status  int
	Message string
}

func (r *RefusalError) Error() string { return "auth: " + r.Message }

// SessionCookie holds the session's token after an OpenID Connect login.
const SessionCookie = "session"

// sessionLife is how long a login lasts.
const sessionLife = 30 * 24 * time.Hour

type Authenticator struct {
	cfg  Config
	q    *db.Queries
	now  func() time.Time
	log  *slog.Logger
	oidc *oidcClient

	// mu makes finding or making a user one step, so two requests from someone new make one user.
	mu sync.Mutex
}

// New returns the authenticator for cfg. client reaches the OpenID Connect server.
func New(cfg Config, q *db.Queries, client *http.Client, now func() time.Time, log *slog.Logger) *Authenticator {
	a := &Authenticator{cfg: cfg, q: q, now: now, log: log}
	if cfg.Mode == ModeOIDC {
		a.oidc = &oidcClient{
			issuer:       cfg.Issuer,
			clientID:     cfg.ClientID,
			clientSecret: cfg.ClientSecret,
			redirectURL:  cfg.PublicURL.JoinPath("/auth/callback").String(),
			client:       client,
		}
	}
	return a
}

func (a *Authenticator) Mode() Mode { return a.cfg.Mode }

// PublicURL is where people open the app, or nil with login off.
func (a *Authenticator) PublicURL() *url.URL { return a.cfg.PublicURL }

// Identify returns the user that r comes from. It returns [ErrNotLoggedIn] when an OpenID Connect login is needed,
// and a [*RefusalError] when the request can't be served at all.
func (a *Authenticator) Identify(r *http.Request) (User, error) {
	switch a.cfg.Mode {
	case ModeHeader:
		return a.fromHeader(r)
	case ModeOIDC:
		return a.fromSession(r)
	case ModeOff:
	}
	return User{ID: store.LocalUserID, Admin: true}, nil
}

func (a *Authenticator) fromHeader(r *http.Request) (User, error) {
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	addr := from.Addr().Unmap()
	if err != nil || !slices.ContainsFunc(a.cfg.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(addr) }) {
		return User{}, &RefusalError{
			Status: http.StatusForbidden,
			Message: "This app takes logins only through its login proxy. Open it at " + a.cfg.PublicURL.String() +
				". If that is where you opened it, add the proxy's address, " + addr.String() +
				", to TRUSTED_PROXIES.",
		}
	}
	email, ok := NormalEmail(r.Header.Get(a.cfg.EmailHeader))
	if !ok {
		return User{}, &RefusalError{
			Status: http.StatusForbidden,
			Message: "The login proxy didn't say who you are. Check that it sends your email in the " +
				a.cfg.EmailHeader + " header.",
		}
	}
	return a.resolve(r.Context(), email)
}

func (a *Authenticator) fromSession(r *http.Request) (User, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return User{}, ErrNotLoggedIn
	}
	u, err := a.q.GetSessionUser(r.Context(), db.GetSessionUserParams{TokenHash: hashToken(c.Value), Now: ts(a.now())})
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotLoggedIn
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: read the session: %w", err)
	}
	return User{ID: u.ID, Email: u.Email.String, Admin: a.isAdmin(u.Email.String)}, nil
}

// resolve finds the user with email, or makes one. The first admin to log in takes over the local user instead, and
// with it everything made while login was off.
func (a *Authenticator) resolve(ctx context.Context, email string) (User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	addr := sql.NullString{String: email, Valid: true}
	u, err := a.q.GetUserByEmail(ctx, addr)
	if errors.Is(err, sql.ErrNoRows) && a.isAdmin(email) {
		if u, err = a.q.ClaimLocalUser(ctx, addr); err == nil {
			a.log.InfoContext(ctx, "auth: the first admin to log in took over the monitors made without login",
				"email", email)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		if u, err = a.q.CreateUser(ctx, addr); err == nil {
			a.log.InfoContext(ctx, "auth: a new user", "email", email)
		}
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: find or make the user %s: %w", email, err)
	}
	return User{ID: u.ID, Email: email, Admin: a.isAdmin(email)}, nil
}

func (a *Authenticator) isAdmin(email string) bool {
	return email != "" && slices.Contains(a.cfg.AdminEmails, email)
}

// maxEmailLen is the longest email address SMTP allows.
const maxEmailLen = 254

// NormalEmail returns s trimmed and in lower case, and whether it looks like an email address.
func NormalEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || len(s) > maxEmailLen {
		return "", false
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

// tokenBytes is the size of the random tokens: sessions, and a login's state and nonce.
const tokenBytes = 32

func randomToken() string {
	b := make([]byte, tokenBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error.
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ts is the store's one time format.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }
